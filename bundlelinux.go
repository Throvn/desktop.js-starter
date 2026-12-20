package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	ait "github.com/Throvn/goappimagetool/pkg/tool"
	diskfs "github.com/diskfs/go-diskfs"
	"github.com/diskfs/go-diskfs/filesystem/squashfs"
)

func addAppIconLinux(bundleLocation string, name string) {
	rawIconPath := filepath.Join(bundleLocation, "..", "assets", "icon.png")
	if _, err := os.Stat(rawIconPath); errors.Is(err, os.ErrNotExist) {
		return
	}

	rawIcon, err := os.Open(rawIconPath)
	if err != nil {
		Fatalf("Could not get app icon.\n%v", err)
	}
	defer rawIcon.Close()

	iconPath := filepath.Join(bundleLocation, filepath.Base(name)+".png")
	file, err := os.Create(iconPath)
	if err != nil {
		Fatalf("Could not create '%s'\n%v", iconPath, err)
	}
	defer file.Close()

	_, err = io.Copy(file, rawIcon)
	if err != nil {
		Fatalf("Could not write icon to '%s': %v", iconPath, err)
	}
}

func createAppDir(name string, arch string) string {
	var location, err = os.Getwd()
	var bundleLocation = filepath.Join(location, name+".AppDir")
	if err != nil {
		Fatalf("Could not get working directory")
	}

	// Set up path for engine executable
	err = os.MkdirAll(filepath.Join(bundleLocation, "usr", "bin"), 0755)
	if err != nil {
		fmt.Printf("%v\n", err.Error())
		Fatalf("Could not create AppDir at '%s'", location)
	}

	var enginePath = setupEngine(filepath.Join(bundleLocation, "usr", "bin"), "linux", arch)

	os.Rename(enginePath, filepath.Join(bundleLocation, "usr", "bin", filepath.Base(name)))

	addAppIconLinux(bundleLocation, name)

	desktopFile, err := os.Create(filepath.Join(bundleLocation, filepath.Base(name)+".desktop"))
	if err != nil {
		Fatal("Could not create '" + filepath.Base(name) + ".desktop' inside of appbundle which is required")
	}
	defer desktopFile.Close()
	desktopFile.WriteString(`[Desktop Entry]
Name=` + filepath.Base(name) + `
Exec=` + filepath.Base(name) + `
Icon=` + filepath.Base(name) + `
Type=Application
Categories=Utility;
`)

	appRunFile, err := os.Create(filepath.Join(bundleLocation, "AppRun"))
	if err != nil {
		Fatalf("Could not create AppRun file in %s %v", bundleLocation, err)
	}
	defer appRunFile.Close()
	// The AppImage is mounted at a random location, so resolve everything relative to the AppRun file.
	// The working directory becomes usr/share, so that paths to assets work like in development.
	appRunFile.WriteString(`#!/bin/sh
HERE="$(dirname "$(readlink -f "$0")")"
cd "$HERE/usr/share"
exec "$HERE/usr/bin/` + filepath.Base(name) + `" run "$HERE/usr/share/javascript/index.js" "$@"
`)
	if err := appRunFile.Chmod(0o755); err != nil {
		Fatalf("Failed to chmod AppRun: %v", err)
	}

	sourceCodeLocation := filepath.Join(bundleLocation, "..", ".internals", "javascript", "index.js")
	sourceCode, err := os.ReadFile(sourceCodeLocation)
	if err != nil {
		Fatalf("Could not read js file at '%s'", sourceCodeLocation)
	}

	err = os.MkdirAll(filepath.Join(bundleLocation, "usr", "share", "javascript"), 0755)
	if err != nil {
		fmt.Printf("%v\n", err.Error())
		Fatalf("Could not create AppDir at '%s'", location)
	}
	err = os.WriteFile(filepath.Join(bundleLocation, "usr", "share", "javascript", "index.js"), sourceCode, 0644)
	if err != nil {
		Fatalf("Could not write js source code to app file")
	}

	// The assets (e.g. fonts) are expected next to the javascript directory.
	assetsLocation := filepath.Join(bundleLocation, "..", "assets")
	if _, err := os.Stat(assetsLocation); err == nil {
		err = os.CopyFS(filepath.Join(bundleLocation, "usr", "share", "assets"), os.DirFS(assetsLocation))
		if err != nil {
			Fatalf("Could not copy assets into the AppDir\n%v", err)
		}
	}

	return bundleLocation
}

func deleteAppDir(name string) {
	dir, err := os.Getwd()
	if err != nil {
		Fatalf("Could not get working directory\n%v", err)
	}
	err = os.RemoveAll(filepath.Join(dir, name+".AppDir"))
	if err != nil {
		Fatalf("Could not remove previous app bundle\nExiting early\n%v", err)
	}
}

// Creates a squashfs image from the given directory at outputPath.
//
// This replaces the function of goappimagetool, which produces images that cannot be read:
// It uses 4KB blocks, which makes the inode of the engine larger than a metadata block,
// and it doesn't keep the file permissions, so nothing inside of the image is executable.
func createSquashFS(srcDir string, outputPath string) {
	dirSize, err := ait.DirSize(srcDir)
	if err != nil {
		Fatalf("Could not determine the size of '%s'\n%v", srcDir, err)
	}

	os.Remove(outputPath)
	image, err := diskfs.Create(outputPath, dirSize*2+1024*1024, diskfs.SectorSize4k)
	if err != nil {
		Fatalf("Could not create '%s'\n%v", outputPath, err)
	}
	// A block size of 0 selects the squashfs default (128KB).
	fs, err := squashfs.Create(image.Backend, image.Size, 0, 0)
	if err != nil {
		Fatalf("Could not create the squashfs file system\n%v", err)
	}

	err = filepath.Walk(srcDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		relPath, err := filepath.Rel(srcDir, path)
		if err != nil || relPath == "." {
			return err
		}

		if info.IsDir() {
			if err := fs.Mkdir(relPath); err != nil {
				return err
			}
			return os.Chmod(filepath.Join(fs.Workspace(), relPath), info.Mode().Perm())
		}

		out, err := fs.OpenFile(relPath, os.O_CREATE|os.O_WRONLY)
		if err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		if _, err := io.Copy(out, in); err != nil {
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
		// The file system is assembled from a workspace directory, which also provides the permissions.
		return os.Chmod(filepath.Join(fs.Workspace(), relPath), info.Mode().Perm())
	})
	if err != nil {
		Fatalf("Could not copy '%s' into the squashfs file system\n%v", srcDir, err)
	}

	err = fs.Finalize(squashfs.FinalizeOptions{Compression: &squashfs.CompressorZstd{}})
	if err != nil {
		Fatalf("Could not write the squashfs file system\n%v", err)
	}

	// The image file was created larger than needed, as the final size is not known upfront.
	// Cut off the unused space. The used size is stored at byte 40 of the squashfs superblock.
	superblock := make([]byte, 48)
	imageFile, err := os.OpenFile(outputPath, os.O_RDWR, 0)
	if err != nil {
		Fatalf("Could not open '%s'\n%v", outputPath, err)
	}
	defer imageFile.Close()
	if _, err := imageFile.ReadAt(superblock, 0); err != nil {
		Fatalf("Could not read the squashfs superblock\n%v", err)
	}
	usedSize := int64(binary.LittleEndian.Uint64(superblock[40:48]))
	// squashfs images are padded to a multiple of 4KB.
	usedSize = (usedSize + 4095) / 4096 * 4096
	if usedSize < image.Size {
		if err := imageFile.Truncate(usedSize); err != nil {
			Fatalf("Could not shrink '%s'\n%v", outputPath, err)
		}
	}
}

// Needs the denormalized arch value. (~~arm64~~ -> aarch64)
func createAppImage(appDir string, arch string) {
	// Currently, always download the AppImage runtime from the official github repo
	// And don't support any signing yet.
	runtimePath := ait.DownloadAppImageEngine(arch)
	defer os.Remove(runtimePath)

	squashFSPath := appDir + ".squashfs"
	createSquashFS(appDir, squashFSPath)
	defer os.Remove(squashFSPath)

	// An AppImage is the runtime followed by the file system.
	appImagePath := strings.TrimSuffix(appDir, ".AppDir") + ".AppImage"
	runtime, err := os.ReadFile(runtimePath)
	if err != nil {
		Fatalf("Could not read the AppImage runtime\n%v", err)
	}
	if err := os.WriteFile(appImagePath, runtime, 0o755); err != nil {
		Fatalf("Could not create '%s'\n%v", appImagePath, err)
	}
	ait.AppendToFile(squashFSPath, appImagePath)
	if err := ait.UpdateMD5(appImagePath, ait.CalculateMD5(appImagePath)); err != nil {
		Fatalf("Could not write the checksum of the AppImage\n%v", err)
	}
	if err := ait.MakeExecutable(appImagePath); err != nil {
		Fatalf("Could not make '%s' executable\n%v", appImagePath, err)
	}

	Infof("Created '%s'", appImagePath)
}

func BundleLinux(name string, arch string) {
	arch = DenormalizeArch(arch)
	// Remove leftovers of a previous run.
	deleteAppDir(name)
	appDirName := createAppDir(name, arch)
	createAppImage(appDirName, arch)
	deleteAppDir(name)
}
