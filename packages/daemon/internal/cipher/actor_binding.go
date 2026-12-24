package cipher

// RegistrarIdentity reads the daemon's own projected service credential at
// each request. No role or worker receives this reader or the bearer.
type RegistrarIdentity struct{ TokenFile string }

func (r RegistrarIdentity) Read() (string, error) {
	return (&Client{TokenFile: r.TokenFile}).serviceToken()
}
