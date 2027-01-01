package wirekit

type PathValues interface {
	PathValue(name string) string
}

type StepPath map[string]string

// PathValue is the value of the wildcard name, "" for one the path does not fill.
func (path StepPath) PathValue(name string) string {
	return path[name]
}
