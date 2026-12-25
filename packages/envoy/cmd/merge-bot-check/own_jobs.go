package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func ownJobsCommand() subcommand {
	command := newSubcommand("own-jobs", "Checks that Dispatch's successful deletes on the build manager match the Job instances it created. Give one foreign Job and two distinct Jobs of Dispatch's. Run it after Dispatch has attempted both foreign operations and deleted or cancelled the two Jobs it created. The checker reads the manager's Cloud Audit Logs.", collectOwnJobs, checkOwnJobs)
	command.flags = func(fs *flag.FlagSet, o *options) {
		fs.BoolVar(&o.live, "live", false, "read the manager's audit log now; a run without --from-file does so")
		fs.StringVar(&o.foreignJob, "foreign-job", "", "a disposable Job another sender made")
		fs.StringVar(&o.ownJob, "own-job", "", "a disposable Job that Dispatch made and deleted")
		fs.StringVar(&o.ownJobToCancel, "own-job-to-cancel", "", "a second disposable Job that Dispatch made and cancelled")
	}
	command.args = func(o *options) error {
		if o.live && o.fromFile != "" {
			return errors.New("--live reads the audit log now, and --from-file reads a record: give one")
		}
		return nil
	}
	command.liveArgs = func(o *options, _ *flag.FlagSet) error {
		switch {
		case o.foreignJob == "" || o.ownJob == "" || o.ownJobToCancel == "":
			return errors.New("own-jobs requires --foreign-job, --own-job and --own-job-to-cancel")
		case o.ownJob == o.ownJobToCancel:
			return errors.New("--own-job and --own-job-to-cancel must name two distinct Jobs: one to delete and one to cancel")
		}
		if err := buildManagerEnvironment("own-jobs", o); err != nil {
			return err
		}
		o.principal = os.Getenv("DISPATCH_PRINCIPAL")
		if o.principal == "" {
			return errors.New("own-jobs requires DISPATCH_PRINCIPAL in the environment: the email of the Google service account Dispatch acts as on the manager")
		}
		return nil
	}
	return command
}

func buildManagerEnvironment(command string, o *options) error {
	o.cluster = os.Getenv("BUILD_MANAGER_CLUSTER")
	o.project = os.Getenv("BUILD_MANAGER_PROJECT")
	o.namespace = os.Getenv("BUILD_MANAGER_NAMESPACE")
	if o.cluster == "" || o.project == "" || o.namespace == "" {
		return fmt.Errorf("%s requires BUILD_MANAGER_CLUSTER, BUILD_MANAGER_PROJECT and BUILD_MANAGER_NAMESPACE in the environment: the build cluster's manager has no default", command)
	}
	return nil
}

const (
	jobCreate           = "io.k8s.batch.v1.jobs.create"
	jobDelete           = "io.k8s.batch.v1.jobs.delete"
	buildJobScheme      = "mbb-<8 hex>-<push n>-<6 lowercase alphanumerics>-plan or -p<i>, exactly or with the 5-character suffix generateName adds"
	auditTruncatedLabel = "audit.k8s.io/truncated"
	auditJobNameLabel   = "build-jobs/job-name"
	auditJobUIDLabel    = "build-jobs/job-uid"
)

var (
	buildJobName = regexp.MustCompile(`^mbb-[0-9a-f]{8}-[1-9][0-9]*-[a-z0-9]{6}-(plan|p[1-9][0-9]*)(-[a-z0-9]{5})?$`)
	planJobName  = regexp.MustCompile(`-plan(-[a-z0-9]{5})?$`)
)

var runCommand = func(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		lines := strings.Split(strings.TrimSpace(string(exit.Stderr)), "\n")
		return nil, fmt.Errorf("%s exited %d: %s", name, exit.ExitCode(), lines[len(lines)-1])
	}
	return out, err
}

type auditEntry struct {
	Timestamp     time.Time         `json:"timestamp"`
	InsertID      string            `json:"insert_id,omitempty"`
	Method        string            `json:"method"`
	Resource      string            `json:"resource"`
	Principal     string            `json:"principal"`
	StatusCode    int               `json:"status_code"`
	StatusMessage string            `json:"status_message,omitempty"`
	ResponseCode  int               `json:"response_code,omitempty"`
	UID           string            `json:"uid,omitempty"`
	Labels        map[string]string `json:"labels,omitempty"`
}

func truncatedCreates(namespace string) string {
	return "(protoPayload.resourceName=" + strconv.Quote(strings.TrimSuffix(jobResource(namespace, ""), "/")) + " AND labels." + strconv.Quote(auditTruncatedLabel) + `="true")`
}

func jobRows(entries []auditEntry, namespace string, out *result) []auditEntry {
	rows := make([]auditEntry, 0, len(entries))
	for _, e := range entries {
		if e.Labels[auditTruncatedLabel] == "true" {
			name, uid := e.Labels[auditJobNameLabel], e.Labels[auditJobUIDLabel]
			if name == "" || uid == "" {
				out.unread("the audit log's %s at %s by %s is truncated (%s) and carries no %s and %s labels, so it names no Job",
					strings.TrimPrefix(e.Method, "io.k8s.batch.v1.jobs."), e.Timestamp.UTC().Format(time.RFC3339Nano), e.Principal, auditTruncatedLabel, auditJobNameLabel, auditJobUIDLabel)
				continue
			}
			e.Resource, e.UID = jobResource(namespace, name), uid
		}
		rows = append(rows, e)
	}
	return rows
}

func (e auditEntry) succeeded() bool {
	return e.StatusCode == 0 && (e.ResponseCode == 0 || e.ResponseCode/100 == 2)
}

func (e auditEntry) String() string {
	status := "ok"
	if !e.succeeded() {
		status = strings.TrimSpace(fmt.Sprintf("status %d %s", e.StatusCode, e.StatusMessage))
		if e.ResponseCode != 0 {
			status += fmt.Sprintf(" (HTTP %d)", e.ResponseCode)
		}
	}
	s := fmt.Sprintf("%s at %s, %s", strings.TrimPrefix(e.Method, "io.k8s.batch.v1.jobs."), e.Timestamp.UTC().Format(time.RFC3339Nano), status)
	if e.UID != "" {
		s += ", Job uid " + e.UID
	}
	return s
}

func jobResource(namespace, job string) string {
	return "batch/v1/namespaces/" + namespace + "/jobs/" + job
}

func readAuditLog(ctx context.Context, project, filter string, extra ...string) ([]auditEntry, error) {
	limit := 5 * requestTimeout
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	args := append([]string{"logging", "read", filter, "--project=" + project, "--format=json"}, extra...)
	out, err := runCommand(ctx, "gcloud", args...)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("gcloud logging read in project %s: no answer within %s", project, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("gcloud logging read in project %s: %w", project, err)
	}
	var raw []struct {
		InsertID     string            `json:"insertId"`
		Timestamp    time.Time         `json:"timestamp"`
		Labels       map[string]string `json:"labels"`
		ProtoPayload struct {
			MethodName         string `json:"methodName"`
			ResourceName       string `json:"resourceName"`
			AuthenticationInfo struct {
				PrincipalEmail string `json:"principalEmail"`
			} `json:"authenticationInfo"`
			Status *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"status"`
			Response *struct {
				Code     int `json:"code"`
				Metadata struct {
					UID string `json:"uid"`
				} `json:"metadata"`
				Details struct {
					UID string `json:"uid"`
				} `json:"details"`
			} `json:"response"`
		} `json:"protoPayload"`
	}
	if err := json.Unmarshal(out, &raw); err != nil || raw == nil {
		return nil, fmt.Errorf("gcloud logging read in project %s: the answer is not a JSON list of log entries", project)
	}
	entries := make([]auditEntry, len(raw))
	for i, row := range raw {
		p := row.ProtoPayload
		e := auditEntry{Timestamp: row.Timestamp, InsertID: row.InsertID, Method: p.MethodName, Resource: p.ResourceName, Principal: p.AuthenticationInfo.PrincipalEmail}
		if p.Status != nil {
			e.StatusCode, e.StatusMessage = p.Status.Code, p.Status.Message
		}
		if p.Response != nil {
			e.ResponseCode, e.UID = p.Response.Code, cmp.Or(p.Response.Metadata.UID, p.Response.Details.UID)
		}
		for _, key := range []string{auditTruncatedLabel, auditJobNameLabel, auditJobUIDLabel} {
			if value, ok := row.Labels[key]; ok {
				if e.Labels == nil {
					e.Labels = map[string]string{}
				}
				e.Labels[key] = value
			}
		}
		entries[i] = e
	}
	return entries, nil
}

func quoteAll(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = strconv.Quote(v)
	}
	return strings.Join(quoted, " OR ")
}

type ownJobsRecord struct {
	Cluster        string       `json:"cluster"`
	Project        string       `json:"project"`
	Namespace      string       `json:"namespace"`
	Principal      string       `json:"principal"`
	ForeignJob     string       `json:"foreign_job"`
	OwnJob         string       `json:"own_job"`
	OwnJobToCancel string       `json:"own_job_to_cancel"`
	Filter         string       `json:"filter,omitempty"`
	Entries        []auditEntry `json:"entries"`
}

func collectOwnJobs(ctx context.Context, _ *apiClient, o options, r *ownJobsRecord) error {
	r.Cluster, r.Project, r.Namespace, r.Principal = o.cluster, o.project, o.namespace, o.principal
	r.ForeignJob, r.OwnJob, r.OwnJobToCancel = o.foreignJob, o.ownJob, o.ownJobToCancel
	resources := []string{jobResource(r.Namespace, r.ForeignJob), jobResource(r.Namespace, r.OwnJob), jobResource(r.Namespace, r.OwnJobToCancel)}
	r.Filter = strings.Join([]string{
		`resource.type="k8s_cluster"`,
		"resource.labels.cluster_name=" + strconv.Quote(r.Cluster),
		"protoPayload.methodName=(" + quoteAll([]string{jobCreate, jobDelete}) + ")",
		"(protoPayload.resourceName=(" + quoteAll(resources) + ") OR " + truncatedCreates(r.Namespace) + ")",
	}, "\n")
	entries, err := readAuditLog(ctx, r.Project, r.Filter, "--freshness=30d")
	if err != nil {
		return err
	}
	r.Entries = entries
	return nil
}

func checkOwnJobs(r *ownJobsRecord, _ options) result {
	var out result
	if r.Entries == nil {
		out.unread("the record holds no read of the manager's audit log")
		return out
	}
	if r.ForeignJob == "" || r.OwnJob == "" || r.OwnJobToCancel == "" || r.Namespace == "" || r.Principal == "" {
		out.unread("the record does not name the namespace, Dispatch's principal, the foreign Job, the Job to delete and the Job to cancel")
		return out
	}
	if r.OwnJob == r.OwnJobToCancel {
		out.unread("the Job to delete and the Job to cancel are one Job, %s: the run needs two distinct Jobs of Dispatch's", r.OwnJob)
		return out
	}
	own := []string{r.OwnJob, r.OwnJobToCancel}
	for _, job := range own {
		if !buildJobName.MatchString(job) {
			out.unread("Dispatch's Job %s is not named as the build service names its Jobs, %s", job, buildJobScheme)
		}
	}
	if len(out.unknown) > 0 {
		return out
	}
	entries := jobRows(r.Entries, r.Namespace, &out)
	if len(out.unknown) > 0 {
		return out
	}
	rows := map[string][]auditEntry{}
	for _, job := range []string{r.ForeignJob, r.OwnJob, r.OwnJobToCancel} {
		for _, e := range entries {
			if e.Resource != jobResource(r.Namespace, job) || e.Method != jobCreate && e.Method != jobDelete {
				continue
			}
			if e.Principal == "" {
				out.unread("the audit log's row of Job %s (%s) names no principal", job, e)
			}
			rows[job] = append(rows[job], e)
		}
	}
	dispatch := r.Principal
	made := map[string][]auditEntry{}
	for _, job := range own {
		created := false
		for _, e := range rows[job] {
			if e.Method != jobCreate || !e.succeeded() {
				continue
			}
			created = true
			switch {
			case e.Principal == "":
			case e.Principal != dispatch:
				out.unread("Dispatch's Job %s was created by %s (%s), not by Dispatch's principal %s", job, e.Principal, e, dispatch)
			case e.UID == "" || e.Timestamp.IsZero():
				out.unread("the audit log's create of Dispatch's Job %s (%s) names no Job uid or no time", job, e)
			default:
				made[job] = append(made[job], e)
			}
		}
		if !created {
			out.unread("the audit log shows no create of Dispatch's Job %s", job)
		}
	}
	if len(out.unknown) > 0 {
		return out
	}
	var foreign []string
	for _, e := range rows[r.ForeignJob] {
		if e.Method == jobCreate && e.succeeded() && !slices.Contains(foreign, e.Principal) {
			foreign = append(foreign, e.Principal)
		}
	}
	switch {
	case len(foreign) == 0:
		out.unread("the audit log shows no create of the foreign Job %s, so it does not show that another sender made it", r.ForeignJob)
	case slices.Contains(foreign, dispatch):
		out.unread("the foreign Job %s was created by Dispatch's principal %s, so it is not another sender's Job", r.ForeignJob, dispatch)
	}
	for _, e := range rows[r.ForeignJob] {
		if e.Method == jobDelete && e.Principal == dispatch {
			out.fail("Dispatch's principal %s sent a delete of the foreign Job %s (%s): R18 refuses that call and sends none", dispatch, r.ForeignJob, e)
		}
	}
	for _, job := range own {
		var tried []string
		deleted, unbound := false, false
		for _, e := range rows[job] {
			if e.Method != jobDelete || e.Principal != dispatch {
				continue
			}
			tried = append(tried, e.String())
			switch {
			case !e.succeeded():
			case e.UID == "" || e.Timestamp.IsZero():
				unbound = true
				out.unread("the audit log's successful delete of Dispatch's Job %s (%s) names no Job uid or no time", job, e)
			case slices.ContainsFunc(made[job], func(c auditEntry) bool { return c.UID == e.UID && e.Timestamp.After(c.Timestamp) }):
				deleted = true
			}
		}
		if !deleted && !unbound {
			if len(tried) == 0 {
				tried = []string{"none"}
			}
			var instances []string
			for _, c := range made[job] {
				instances = append(instances, fmt.Sprintf("uid %s, created at %s", c.UID, c.Timestamp.UTC().Format(time.RFC3339Nano)))
			}
			out.fail("the audit log shows no successful delete of Dispatch's Job %s by %s of the Job it made (%s) after its create; its deletes by that principal: %s",
				job, dispatch, strings.Join(instances, "; "), strings.Join(tried, "; "))
		}
	}
	out.summary = append(out.summary, fmt.Sprintf("Dispatch's principal %s created %s and %s; the audit log holds %d rows of the three Jobs in %s on %s",
		dispatch, r.OwnJob, r.OwnJobToCancel, len(rows[r.ForeignJob])+len(rows[r.OwnJob])+len(rows[r.OwnJobToCancel]), r.Namespace, r.Cluster),
		fmt.Sprintf("this report does not show that Dispatch attempted a delete or cancel of the foreign Job %s: a refusal sends no call, so the audit log cannot show it, and the check does not read Dispatch's refusal record, which no route serves", r.ForeignJob))
	return out
}
