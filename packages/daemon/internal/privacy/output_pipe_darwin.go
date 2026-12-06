//go:build darwin

package privacy

// FIONREAD is _IOR('f', 127, int), from Darwin's sys/filio.h. x/sys/unix does not
// export the macro. Its payload is a C int on both supported Darwin architectures.
const outputBytesAvailable = 0x4004667f
