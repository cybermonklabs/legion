package session

func InstanceMatches(stored, requested string) bool {
	return stored == "" || requested == "" || stored == requested
}
