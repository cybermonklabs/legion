package heldinputs

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// AuthObservations is deployment-owned evidence, not an auth-placement entry.
type AuthObservations struct {
	SchemaVersion              int               `json:"schemaVersion"`
	RolloutsEndedAt            *string           `json:"rolloutsEndedAt"`
	MaxTerminationGraceSeconds *int64            `json:"maxTerminationGraceSeconds"`
	Deployments                []AuthDeployment  `json:"deployments"`
	Floors                     map[string]string `json:"floors"`
}

// AuthDeployment retains both complete reads, including failed calls and zero-only history.
type AuthDeployment struct {
	Cluster       string           `json:"cluster"`
	Namespace     string           `json:"namespace"`
	Name          string           `json:"name"`
	Reads         []DeploymentRead `json:"reads"`
	PlacementRead ObservationRead  `json:"placementRead"`
	ReplicaSets   []AuthReplicaSet `json:"replicaSets"`
}

// ObservationRead records a classified read result without a response body.
type ObservationRead struct {
	At     string `json:"at"`
	Status string `json:"status"`
	Error  string `json:"error"`
}

// DeploymentRead adds a nullable Deployment generation to a read result.
type DeploymentRead struct {
	At         string `json:"at"`
	Status     string `json:"status"`
	Error      string `json:"error"`
	Generation *int64 `json:"generation"`
}

// ReplicaSetRead retains counts and metadata generation at one complete read.
type ReplicaSetRead struct {
	Generation          int64  `json:"generation"`
	Replicas            int64  `json:"replicas"`
	TerminatingReplicas *int64 `json:"terminatingReplicas"`
}

// AuthReplicaSet distinguishes absent evidence from a known empty denied-family list.
type AuthReplicaSet struct {
	Name           string            `json:"name"`
	TemplateHash   string            `json:"templateHash"`
	First          *ReplicaSetRead   `json:"first"`
	Second         *ReplicaSetRead   `json:"second"`
	Commit         *string           `json:"commit"`
	Placements     map[string]string `json:"placements"`
	DeniedFamilies []string          `json:"deniedFamilies"`
}

// ParseAuthObservations validates the complete strict wire shape, not its sufficiency for a step.
func ParseAuthObservations(data []byte) (*AuthObservations, error) {
	var out AuthObservations
	if err := strictJSON(data, &out); err != nil {
		return nil, err
	}
	if out.SchemaVersion != 1 || out.Deployments == nil || out.Floors == nil || out.MaxTerminationGraceSeconds != nil && *out.MaxTerminationGraceSeconds < 0 {
		return nil, errors.New("malformed auth observations")
	}
	if out.RolloutsEndedAt != nil && !validTime(*out.RolloutsEndedAt) {
		return nil, errors.New("malformed rollout time")
	}
	for commit, verdict := range out.Floors {
		if !validCommit(commit) || verdict != "yes" && verdict != "no" && verdict != "unknown" {
			return nil, errors.New("malformed floor evidence")
		}
	}
	names := map[string]bool{}
	for _, deployment := range out.Deployments {
		if deployment.Cluster != "hub" && deployment.Cluster != "cipher" || !validName(deployment.Namespace) || !validDNS(deployment.Name) || names[deployment.Name] || len(deployment.Reads) != 2 {
			return nil, errors.New("malformed auth deployment")
		}
		names[deployment.Name] = true
		if !validRead(deployment.PlacementRead) {
			return nil, errors.New("malformed placement read")
		}
		for _, read := range deployment.Reads {
			if !validRead(ObservationRead{read.At, read.Status, read.Error}) || read.Generation != nil && (*read.Generation < 1 || read.Status != "ok") {
				return nil, errors.New("malformed deployment read")
			}
		}
		bothFailed := deployment.Reads[0].Status != "ok" && deployment.Reads[1].Status != "ok"
		if bothFailed != (deployment.ReplicaSets == nil) {
			return nil, errors.New("failed reads must retain unknown ReplicaSets")
		}
		sets := map[string]bool{}
		for _, set := range deployment.ReplicaSets {
			if !validDNS(set.Name) || set.TemplateHash == "" || sets[set.Name] {
				return nil, errors.New("malformed ReplicaSet identity")
			}
			sets[set.Name] = true
			for i, read := range []*ReplicaSetRead{set.First, set.Second} {
				if read == nil {
					continue
				}
				if deployment.Reads[i].Status != "ok" || read.Generation < 1 || read.Replicas < 0 || read.TerminatingReplicas != nil && *read.TerminatingReplicas < 0 {
					return nil, errors.New("malformed ReplicaSet read")
				}
			}
			if set.First == nil && set.Second == nil {
				return nil, errors.New("ReplicaSet absent from both reads")
			}
			if set.Commit != nil && !validCommit(*set.Commit) {
				return nil, errors.New("malformed ReplicaSet commit")
			}
			for step, digest := range set.Placements {
				if !validName(step) || !validDigest(digest) {
					return nil, errors.New("malformed placement digest")
				}
			}
			if set.DeniedFamilies != nil && !uniqueStrings(set.DeniedFamilies, validFilter) {
				return nil, errors.New("malformed denied families")
			}
			if !set.live() && (set.Commit != nil || set.Placements != nil || set.DeniedFamilies != nil) {
				return nil, errors.New("nonlive ReplicaSet carries executable evidence")
			}
		}
	}
	return &out, nil
}

func validTime(v string) bool {
	_, err := time.Parse(time.RFC3339Nano, v)
	return err == nil && len(v) > 0 && v[len(v)-1] == 'Z'
}
func validRead(r ObservationRead) bool {
	return validTime(r.At) && (r.Status == "ok" && r.Error == "" || (r.Status == "refused" || r.Status == "failed") && r.Error != "")
}
func (r AuthReplicaSet) live() bool {
	for _, read := range []*ReplicaSetRead{r.First, r.Second} {
		if read != nil && (read.Replicas > 0 || read.TerminatingReplicas != nil && *read.TerminatingReplicas > 0) {
			return true
		}
	}
	return false
}
func (r AuthReplicaSet) zeroOnly() bool { return r.First != nil && r.Second != nil && !r.live() }

// RequireFloor refuses stale generations, changed complete sets and unknown or negative answers.
func (a *AuthObservations) RequireFloor(commit string) error {
	if !validCommit(commit) || a.Floors[commit] != "yes" || a.RolloutsEndedAt == nil || a.MaxTerminationGraceSeconds == nil {
		return errors.New("auth floor has no affirmative complete evidence")
	}
	for _, d := range a.Deployments {
		first, second := d.Reads[0], d.Reads[1]
		if first.Status != "ok" || second.Status != "ok" || first.Generation == nil || second.Generation == nil || *first.Generation != *second.Generation || d.PlacementRead.Status != "ok" {
			return errors.New("auth floor has changed or unknown Deployment generation")
		}
		at1, _ := time.Parse(time.RFC3339Nano, first.At)
		at2, _ := time.Parse(time.RFC3339Nano, second.At)
		if at2.Sub(at1) < time.Duration(*a.MaxTerminationGraceSeconds)*time.Second+30*time.Second {
			return errors.New("auth floor reads are too close")
		}
		for _, set := range d.ReplicaSets {
			if set.First == nil || set.Second == nil || set.First.Generation != set.Second.Generation {
				return errors.New("auth floor has changed complete ReplicaSet evidence")
			}
			if set.zeroOnly() {
				continue
			}
			if !set.live() || set.Commit == nil {
				return errors.New("auth floor has unknown relevant revision")
			}
		}
	}
	return nil
}

// Revisions returns only observed live or terminating revisions, without zero-only history.
func (a *AuthObservations) Revisions() []string {
	var out []string
	for _, d := range a.Deployments {
		for _, set := range d.ReplicaSets {
			if set.live() && set.Commit != nil {
				out = append(out, *set.Commit)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// RequireDeploymentNames binds evidence to the caller's complete committed login-service population.
func (a *AuthObservations) RequireDeploymentNames(names []string) error {
	got := make([]string, 0, len(a.Deployments))
	for _, d := range a.Deployments {
		got = append(got, d.Name)
	}
	slices.Sort(got)
	want := slices.Clone(names)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		return fmt.Errorf("auth deployment population does not match the declared login services")
	}
	return nil
}
