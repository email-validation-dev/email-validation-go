//go:build windows

package emailvalidation

import (
	"io/fs"
	"os"
	"syscall"
)

// oNoFollow: Windows has no such flag. The exclusive create (CREATE_NEW never opens an existing name, a link
// included) and the same-file and one-name checks stand in for it.
const oNoFollow = 0

// continuable reports whether a partial file may be continued: one name only (Windows has no POSIX owners).
func continuable(info fs.FileInfo, name string) bool { return oneName(info, name, nil) }

// oneName reports whether the file has no other name (one hard link): from the open file f, else from name itself
// (opened as a reparse point, so a link is never followed).
func oneName(_ fs.FileInfo, name string, f *os.File) bool {
	var h syscall.Handle
	if f != nil {
		h = syscall.Handle(f.Fd())
	} else {
		p, err := syscall.UTF16PtrFromString(name)
		if err != nil {
			return false
		}
		h, err = syscall.CreateFile(p, 0, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
			nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_OPEN_REPARSE_POINT|syscall.FILE_FLAG_BACKUP_SEMANTICS, 0)
		if err != nil {
			return false
		}
		defer syscall.CloseHandle(h)
	}
	var d syscall.ByHandleFileInformation
	return syscall.GetFileInformationByHandle(h, &d) == nil && d.NumberOfLinks == 1
}

// ownerOnly: Windows has no POSIX permission bits.
func ownerOnly(*os.File) error { return nil }
