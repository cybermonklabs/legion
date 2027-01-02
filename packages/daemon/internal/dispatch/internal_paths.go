package dispatch

import (
	"net/url"
	"strconv"
)

// internalPrefix holds the calls of Dispatch that only its own programs make.
const internalPrefix = "/api/internal"

func internalIssuePath(issue string) string {
	return internalPrefix + "/issues/" + url.PathEscape(issue)
}

func internalProjectPath(project string) string {
	return internalPrefix + "/projects/" + url.PathEscape(project)
}

func internalRunPath(issue, run string) string {
	return internalIssuePath(issue) + "/runs/" + url.PathEscape(run)
}

func internalLaunchPath(issue, run string, launch uint64) string {
	return internalRunPath(issue, run) + "/launches/" + strconv.FormatUint(launch, 10)
}
