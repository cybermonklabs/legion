package githubrate

type WindowSample struct {
	Installation, Resource string
	Used                   int
	Taken                  bool
}
