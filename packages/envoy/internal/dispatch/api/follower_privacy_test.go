package api

import (
	"net/http"
	"testing"
)

var followerReaders = []followerReader{
	{login: "bob@example.com", kind: "full"},
	{login: "carol@example.com", kind: "restricted", project: brokerTestProject},
	{login: "erin@example.com", kind: "full", project: secondPrivateProject},
}

func (rig *privateProjectRig) seedReader(t *testing.T, reader followerReader) {
	t.Helper()
	if reader.project == secondPrivateProject {
		requireTaken(t, "create "+secondPrivateProject, rig.asPerson(t, http.MethodPost, "/api/v1/projects",
			map[string]any{"key": secondPrivateProject, "name": secondPrivateProject}), http.StatusCreated)
		rig.alsoPrivate = append(rig.alsoPrivate, secondPrivateProject)
	}
	seedMember(t, rig.database, rig.deps, reader.login, reader.kind, reader.project)
}

type followerReader struct{ login, kind, project string }
