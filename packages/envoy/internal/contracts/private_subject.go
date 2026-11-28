package contracts

import "strings"

// privatePrefix begins every name in the private form: private.<P>.<the whole public name>.
const privatePrefix = "private."

// PrivateSubject is subject in the private form of project: private.<project>.<subject>. A
// project's private messages are stored and sent under this form alone, so a NATS permission can
// name one project's messages by its prefix.
//
// Carried for dispatch://INFRA-6179 by INFRA-6180 until INFRA-6179's branch lands; INFRA-6179's
// own definition replaces this file then.
func PrivateSubject(project, subject string) string {
	return privatePrefix + project + "." + subject
}

// SplitPrivate reads a name in the private form: its project and its public name, ok true only
// for private.<P>.<S> where P is a whole project key (ProjectKeyPattern) and S begins
// notifications.
func SplitPrivate(subject string) (project, rest string, ok bool) {
	after, found := strings.CutPrefix(subject, privatePrefix)
	if !found {
		return "", "", false
	}
	project, rest, found = strings.Cut(after, ".")
	if !found || !projectKey.MatchString(project) || !strings.HasPrefix(rest, "notifications.") {
		return "", "", false
	}
	return project, rest, true
}
