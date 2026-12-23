package api

// sizeRoutesPlan is a plan of tasks a and b, each opening with the attributes attrs gives it.
func sizeRoutesPlan(a, b string) string {
	opener := func(id, attrs string) string {
		if attrs == "" {
			return "{#" + id + "}"
		}
		return "{#" + id + " " + attrs + "}"
	}
	return ":::plan_task" + opener("a", a) + "\nFirst task.\n:::\n\n:::plan_task" + opener("b", b) + "\nSecond task.\n:::\n\nNotes.\n"
}
