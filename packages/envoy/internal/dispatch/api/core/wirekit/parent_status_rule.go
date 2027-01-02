package wirekit

func IssueBelowForComment(commentProject, key string) string {
	if LegionProjectOf(key) != commentProject {
		return "an issue"
	}
	return key
}
