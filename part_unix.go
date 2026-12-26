//go:build unix

package emailvalidation

import (
	"io/fs"
	"os"
	"syscall"
)

// oNoFollow makes an open of the partial file fail on a symbolic link instead of following it.
const oNoFollow = syscall.O_NOFOLLOW

// geteuid is this user's id (a variable so tests can be another user).
var geteuid = os.Geteuid

// continuable reports whether a partial file may be continued: one name only, owned by this user.
func continuable(info fs.FileInfo, name string) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == geteuid() && oneName(info, name, nil)
}

// oneName reports whether the file of info has no other name (one hard link).
func oneName(info fs.FileInfo, _ string, _ *os.File) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Nlink == 1
}

// ownerOnly makes the open partial file readable and writable by its owner only.
func ownerOnly(f *os.File) error { return f.Chmod(0o600) }
