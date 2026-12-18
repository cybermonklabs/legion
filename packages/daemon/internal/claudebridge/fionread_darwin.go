package claudebridge

// fionread counts the bytes in a pipe's buffer: FIONREAD, _IOR('f', 127, int) in Darwin's
// <sys/filio.h>. x/sys/unix does not name it on Darwin.
const fionread = 0x4004667f
