package bus

// WithOneConnectTry has Connect dial its servers once and answer that dial's error at once, in place
// of its tries a second apart, for a caller that decides before each dial whether it may dial, and
// waits between them itself.
func WithOneConnectTry() ConnectOption {
	return clientOption(func(o *connectOpts) { o.oneConnectTry = true })
}
