package ghairlock

// CaptureWithSystemRoots is Capture with the system store read from files and dirs in place of
// the machine's, so a test names the certificates the store holds.
func CaptureWithSystemRoots(environ []string, profile, out string, files, dirs []string) error {
	return capture(environ, profile, out, files, dirs)
}
