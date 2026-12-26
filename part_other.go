//go:build !unix && !windows

package emailvalidation

import (
	"io/fs"
	"os"
)

// Elsewhere (no POSIX links or owners): the exclusive create and the same-file check stand alone.
const oNoFollow = 0

func continuable(fs.FileInfo, string) bool { return true }

func oneName(fs.FileInfo, string, *os.File) bool { return true }

func ownerOnly(*os.File) error { return nil }
