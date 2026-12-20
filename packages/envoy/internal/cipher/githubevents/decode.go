package githubevents

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The kinds of event the reader reads, the label its metrics name each by.
const (
	kindWorkflowRun = contracts.GithubWorkflowRun
	kindWorkflowJob = contracts.GithubWorkflowJob
	kindStatus      = "status"
	kindUnknown     = "unknown"
)

// The forms an event comes in, the label broker_github_events_total names each by: the CI lane's
// envelope of the body whole, GitHub's lane's copy of the body whole, either lane's marker of a
// body the hub could not take whole, and a message the reader cannot key an object by.
const (
	formLane        = "lane"
	formCopy        = "copy"
	formMarker      = "marker"
	formUndecodable = "undecodable"
)

// decoded is what one message says: its kind and form, the object it moves (a run or a commit),
// the completion it marks, and the time its body names, zero for none.
type decoded struct {
	kind, form string
	object     *Object
	attempt    *attemptKey
	job        *jobKey
	bodyTime   time.Time
	// why is why a message is undecodable, for its debug line.
	why string
}

// envelope is the part of a bus envelope the reader reads: its payload, the body GitHub sent or a
// marker naming it (contracts.GithubCIEnvelope, contracts.GithubCIMarkerEnvelope).
type envelope struct {
	Payload string `json:"payload"`
}

// body is the part of a webhook body the reader reads. A status's fields are the body's own.
type body struct {
	BodyOmitted string `json:"body_omitted"`
	Action      string `json:"action"`
	Repository  struct {
		FullName string `json:"full_name"`
		Name     string `json:"name"`
		Owner    struct {
			Login string `json:"login"`
		} `json:"owner"`
	} `json:"repository"`
	WorkflowRun *struct {
		ID         json.RawMessage `json:"id"`
		RunAttempt json.RawMessage `json:"run_attempt"`
		UpdatedAt  string          `json:"updated_at"`
	} `json:"workflow_run"`
	WorkflowJob *struct {
		ID          json.RawMessage `json:"id"`
		CompletedAt *string         `json:"completed_at"`
		StartedAt   string          `json:"started_at"`
	} `json:"workflow_job"`
	SHA       string `json:"sha"`
	UpdatedAt string `json:"updated_at"`
}

// decode reads a message on subject holding data: on the CI lane,
// notifications.ci.<owner>.<repo>.<workflow_run|workflow_job>; on GitHub's lane,
// notifications.github.<owner>.<repo>.ci.<workflow_run|workflow_job|status>.<token>. Its kind is
// the subject's, and its object and its repository the body's, since a subject token is the
// repository's name sanitized. A message whose object it cannot key canonically (decimal ids with
// no leading zero, a 40-character hexadecimal SHA, an owner/name repository) is undecodable: a key
// no route reads could never meet its event.
func decode(subject string, data []byte) decoded {
	d := decoded{kind: kindUnknown, form: formUndecodable}
	tokens := strings.Split(subject, ".")
	switch {
	case strings.HasPrefix(subject, contracts.CITopicPrefix) && len(tokens) == 5:
		d.kind, d.form = tokens[4], formLane
	case strings.HasPrefix(subject, contracts.GithubTopicPrefix) && len(tokens) == 7 && tokens[4] == "ci":
		d.kind, d.form = tokens[5], formCopy
	default:
		return d.undecodable("a subject of neither lane's CI form")
	}
	if d.kind != kindWorkflowRun && d.kind != kindWorkflowJob && (d.kind != kindStatus || d.form != formCopy) {
		kind := d.kind
		d.kind = kindUnknown
		return d.undecodable("an event of kind " + kind)
	}
	var e envelope
	if err := json.Unmarshal(data, &e); err != nil {
		return d.undecodable("an envelope that is no JSON object")
	}
	payload := []byte(e.Payload)
	var b body
	if err := json.Unmarshal(payload, &b); err != nil {
		var probe struct {
			BodyOmitted string `json:"body_omitted"`
		}
		if json.Unmarshal(payload, &probe) != nil || probe.BodyOmitted == "" {
			return d.undecodable("a payload that is no body")
		}
		b.BodyOmitted = probe.BodyOmitted
	}
	if b.BodyOmitted != "" {
		return d.marker(payload)
	}
	return d.fromBody(b)
}

// marker reads a marker's payload (contracts.GithubCIMarker), whose event must be the subject's.
func (d decoded) marker(payload []byte) decoded {
	d.form = formMarker
	var m contracts.GithubCIMarker
	if err := json.Unmarshal(payload, &m); err != nil {
		return d.undecodable("a marker that does not decode")
	}
	if m.Event != d.kind {
		return d.undecodable("a marker of event " + m.Event)
	}
	owner, name, _ := strings.Cut(m.Repository, "/")
	repo, ok := repoKey(owner, name)
	if !ok {
		return d.undecodable("a marker that names no owner/name repository")
	}
	switch d.kind {
	case kindWorkflowRun:
		return d.run(repo, m.ObjectID, m.RunAttempt, m.Action)
	case kindWorkflowJob:
		return d.jobOf(repo, m.ObjectID, m.Action)
	}
	return d.commit(repo, m.HeadSHA)
}

// fromBody reads a webhook body of the subject's kind.
func (d decoded) fromBody(b body) decoded {
	owner, name, _ := strings.Cut(b.Repository.FullName, "/")
	if owner == "" || name == "" {
		owner, name = b.Repository.Owner.Login, b.Repository.Name
	}
	repo, ok := repoKey(owner, name)
	if !ok {
		return d.undecodable("a body that names no owner/name repository")
	}
	switch d.kind {
	case kindWorkflowRun:
		if b.WorkflowRun == nil {
			return d.undecodable("a body that holds no workflow_run")
		}
		d.bodyTime = bodyTime(b.WorkflowRun.UpdatedAt)
		return d.run(repo, string(b.WorkflowRun.ID), string(b.WorkflowRun.RunAttempt), b.Action)
	case kindWorkflowJob:
		if b.WorkflowJob == nil {
			return d.undecodable("a body that holds no workflow_job")
		}
		if completed := b.WorkflowJob.CompletedAt; completed != nil && *completed != "" {
			d.bodyTime = bodyTime(*completed)
		} else {
			d.bodyTime = bodyTime(b.WorkflowJob.StartedAt)
		}
		return d.jobOf(repo, string(b.WorkflowJob.ID), b.Action)
	}
	d.bodyTime = bodyTime(b.UpdatedAt)
	return d.commit(repo, b.SHA)
}

// run is a workflow_run of run id, attempt attempt, of repo: it moves the run, and a completed one
// marks its attempt.
func (d decoded) run(repo, id, attempt, action string) decoded {
	runID, idOK := canonicalID(id)
	runAttempt, attemptOK := canonicalID(attempt)
	if !idOK || !attemptOK {
		return d.undecodable("a run id or attempt that is no decimal with no leading zero")
	}
	d.object = &Object{Repo: repo, Kind: KindRun, ID: id}
	if action == "completed" {
		d.attempt = &attemptKey{repo: repo, run: runID, attempt: runAttempt}
	}
	return d
}

// jobOf is a workflow_job of job id of repo: a completed one marks the job, and it moves no
// object, since no route events keep fresh reads a job.
func (d decoded) jobOf(repo, id, action string) decoded {
	jobID, ok := canonicalID(id)
	if !ok {
		return d.undecodable("a job id that is no decimal with no leading zero")
	}
	if action == "completed" {
		d.job = &jobKey{repo: repo, job: jobID}
	}
	return d
}

// commit is a status of commit sha of repo: it moves the commit, keyed by its SHA in lower case,
// as GitHub writes one and a route's canonical SHA reads it.
func (d decoded) commit(repo, sha string) decoded {
	lower := strings.ToLower(sha)
	if len(sha) != 40 || strings.Trim(lower, "0123456789abcdef") != "" {
		return d.undecodable("a commit that is no 40-character SHA")
	}
	d.object = &Object{Repo: repo, Kind: KindCommit, ID: lower}
	return d
}

func (d decoded) undecodable(why string) decoded {
	d.form, d.object, d.attempt, d.job, d.bodyTime, d.why = formUndecodable, nil, nil, nil, time.Time{}, why
	return d
}

// repoKey is owner/name in lower case, and whether both are given and neither holds a '/'.
func repoKey(owner, name string) (string, bool) {
	if owner == "" || name == "" || strings.Contains(owner, "/") || strings.Contains(name, "/") {
		return "", false
	}
	return strings.ToLower(owner + "/" + name), true
}

// canonicalID reads text, a JSON number's text or a marker's decimal string, as an id: decimal
// digits with no leading zero, within int64.
func canonicalID(text string) (int64, bool) {
	if text == "" || text[0] < '1' || text[0] > '9' || strings.Trim(text, "0123456789") != "" {
		return 0, false
	}
	id, err := strconv.ParseInt(text, 10, 64)
	return id, err == nil
}

// bodyTime is a time a body names, as GitHub writes one (RFC 3339), and zero for none.
func bodyTime(text string) time.Time {
	at, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return time.Time{}
	}
	return at
}
