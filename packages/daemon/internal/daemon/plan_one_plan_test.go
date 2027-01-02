package daemon

import (
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type stored struct {
	id      string
	version int
}

func (r *ownerStepsRig) upload(name, markdown, token string) stored {
	r.t.Helper()
	body := map[string]any{"name": name, "content": markdown}
	if token != "" {
		body["precondition"] = map[string]string{"document": token}
	}
	var answer struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/artifacts", body, http.StatusCreated, &answer)
	if answer.Artifact.ID == "" || answer.Version.Number == 0 {
		r.t.Fatalf("Dispatch answered the upload of %s on %s with no document or no version: %+v", name, r.key, answer)
	}
	return stored{id: answer.Artifact.ID, version: answer.Version.Number}
}

type liveBlock struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	From       int    `json:"from"`
	To         int    `json:"to"`
	Token      string `json:"token"`
	References struct {
		Comments int `json:"comments"`
	} `json:"references"`
}

type liveDocument struct {
	Markdown string      `json:"markdown"`
	Token    string      `json:"token"`
	Version  *int        `json:"version"`
	Blocks   []liveBlock `json:"blocks"`
}

func (r *ownerStepsRig) live(artifact string) liveDocument {
	r.t.Helper()
	var read liveDocument
	r.person(http.MethodGet, "/api/v1/artifacts/"+artifact+"/text?blocks=true", nil, http.StatusOK, &read)
	if read.Version == nil || read.Token == "" {
		r.t.Fatalf("the read of %s names no version or no token: %+v", artifact, read)
	}
	return read
}

type review struct {
	state           string
	version, latest int
}

func (r *ownerStepsRig) approval(artifact string) review {
	r.t.Helper()
	var read struct {
		Approval *struct {
			State         string `json:"state"`
			Version       *int   `json:"version"`
			LatestVersion int    `json:"latest_version"`
		} `json:"approval"`
	}
	r.person(http.MethodGet, "/api/v1/artifacts/"+artifact, nil, http.StatusOK, &read)
	if read.Approval == nil || read.Approval.Version == nil {
		return review{}
	}
	return review{state: read.Approval.State, version: *read.Approval.Version, latest: read.Approval.LatestVersion}
}

func stepAt(place int, role claim.Role) runningAct {
	return runningAct{Kind: "step", Place: place, Role: string(role)}
}
