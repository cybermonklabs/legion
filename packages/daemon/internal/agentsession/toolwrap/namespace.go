package toolwrap

// BackgroundProcess names a live process inside the call's private PID namespace.
// Command is its executable name, never its arguments.
type BackgroundProcess struct {
	PID     int    `json:"pid"`
	Command string `json:"command"`
}
