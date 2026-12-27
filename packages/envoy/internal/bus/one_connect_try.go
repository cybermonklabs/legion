package bus

// WithOneConnectTry has Connect dial its servers once and answer that dial's error at once, in place
// of its tries a second apart, for a caller that decides before each dial whether it may dial, and
// waits between them itself. It changes nothing beside WithCredentialWait, which has Connect dial
// again for as long as the servers refuse its credential, nor beside WithConnectInBackground, which
// goes on dialing after Connect returned.
func WithOneConnectTry() ConnectOption {
	return clientOption(func(o *connectOpts) { o.oneConnectTry = true })
}
