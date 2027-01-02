package ghbranch

// CommentMarker is the suffix `legion gh` uses to find a keyed comment after a lost
// response. The ID is 16 lower-case hexadecimal digits.
func CommentMarker(id string) string {
	return "\n\n<!-- legion-key: " + id + " -->"
}
