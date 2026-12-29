package natscensus

// Seam is where a test acts between the requests of a server's pass, and sees a pass start again.
type Seam = seam

// WithSeam is o with s as its seam.
func WithSeam(o Options, s Seam) Options {
	o.seam = s
	return o
}
