//go:build !linux

package paneuser

// fionread is the ioctl that answers how many bytes a pipe holds (heldOutput): FIONREAD of
// macOS's <sys/filio.h>, _IOR('f', 127, int), which golang.org/x/sys/unix does not name there.
const fionread = 0x4004667f
