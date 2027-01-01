package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func ownJobsCommand() subcommand {
	command := newSubcommand("own-jobs", "Checks that Dispatch's successful deletes on the build manager match the Job instances it created. Give one foreign Job and two distinct Jobs of Dispatch's. Run it after Dispatch has attempted both foreign operations and deleted or cancelled the two Jobs it created. The checker reads the manager's Cloud Audit Logs.", collectOwnJobs, checkOwnJobs)
	// own-jobs reads the build manager's audit log alone, and no GitHub repository.
	command.noRepo = true
	command.flags = func(fs *flag.FlagSet, o *options) {
		buildManagerFlags(fs, o)
		jobPrefixFlag(fs, o, "--own-job and --own-job-to-cancel")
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
	command.liveArgs = func(o *options, fs *flag.FlagSet) error {
		switch {
		case o.foreignJob == "" || o.ownJob == "" || o.ownJobToCancel == "":
			return errors.New("own-jobs requires --foreign-job, --own-job and --own-job-to-cancel")
		case o.foreignJob == o.ownJob || o.foreignJob == o.ownJobToCancel:
			return errors.New("--foreign-job must differ from both owned Jobs")
		case o.ownJob == o.ownJobToCancel:
			return errors.New("--own-job and --own-job-to-cancel must name two distinct Jobs: one to delete and one to cancel")
		}
		if err := requireBuildManager("own-jobs", o); err != nil {
			return err
		}
		return validateReplayArguments(fs, jobPrefixArgument(o))
	}
	command.replayArgs = func(o *options, fs *flag.FlagSet) error {
		if err := validateReplayArguments(fs,
			replayArgument{"foreign-job", strings.TrimSpace(o.foreignJob) != "", "name the foreign Job"},
			replayArgument{"own-job", strings.TrimSpace(o.ownJob) != "", "name Dispatch's deleted Job"},
			replayArgument{"own-job-to-cancel", strings.TrimSpace(o.ownJobToCancel) != "", "name Dispatch's cancelled Job"},
			jobPrefixArgument(o),
		); err != nil {
			return err
		}
		return validateBuildManagerReplay(o, fs)
	}
	command.prepare = func(data any, o options, fs *flag.FlagSet) error {
		r := data.(*ownJobsRecord)
		return prepareBuildReplay(o, fs, map[string]*string{
			"cluster": &r.Cluster, "project": &r.Project, "namespace": &r.Namespace, "principal": &r.Principal,
			"foreign-job": &r.ForeignJob, "own-job": &r.OwnJob, "own-job-to-cancel": &r.OwnJobToCancel, "job-prefix": &r.JobPrefix,
		})
	}
	return command
}

func buildManagerFlags(fs *flag.FlagSet, o *options) {
	fs.StringVar(&o.cluster, "cluster", "", "the build manager cluster named in the audit log")
	fs.StringVar(&o.project, "project", "", "the cloud project that holds the manager's audit log")
	fs.StringVar(&o.namespace, "namespace", "", "the Kubernetes namespace of the build Jobs")
	fs.StringVar(&o.principal, "principal", "", "Dispatch's identity in the manager's audit log")
}

func validateBuildManagerReplay(o *options, fs *flag.FlagSet) error {
	return validateReplayArguments(fs,
		replayArgument{"cluster", strings.TrimSpace(o.cluster) != "", "name the build manager cluster"},
		replayArgument{"project", strings.TrimSpace(o.project) != "", "name the cloud project"},
		replayArgument{"namespace", strings.TrimSpace(o.namespace) != "", "name the Kubernetes namespace"},
		replayArgument{"principal", strings.TrimSpace(o.principal) != "", "name Dispatch's identity in the manager audit log"},
	)
}

func requireBuildManager(command string, o *options) error {
	if o.principal == "" {
		return fmt.Errorf("%s requires --principal, Dispatch's identity in the manager audit log", command)
	}
	if o.cluster == "" || o.project == "" || o.namespace == "" {
		return fmt.Errorf("%s requires --cluster, --project and --namespace for the manager audit log", command)
	}
	return nil
}

const jobPrefixRule = "lowercase letters, digits and hyphens, starting with a letter or digit and ending in -"

const buildJobTail = `(kata-)?[0-9a-f]{8}-[1-9][0-9]*-[a-z0-9]{6}-(plan|p[1-9][0-9]*)(-[a-z0-9]{5})?$`

var (
	jobPrefixName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*-$`)
	prefixedJob   = regexp.MustCompile(`^([a-z0-9][a-z0-9-]*?-)` + buildJobTail)
	planJobName   = regexp.MustCompile(`-plan(-[a-z0-9]{5})?$`)
)

func jobPrefixFlag(fs *flag.FlagSet, o *options, names string) {
	fs.StringVar(&o.jobPrefix, "job-prefix", "", "the prefix of the build service's Job names, "+jobPrefixRule+"; without it, the prefix that "+names+" share")
}

func validJobPrefix(prefix string) bool { return jobPrefixName.MatchString(prefix) }

func jobPrefixArgument(o *options) replayArgument {
	return replayArgument{"job-prefix", validJobPrefix(o.jobPrefix), "be the prefix of the build service's Job names: " + jobPrefixRule}
}

func buildJobPrefix(recorded string, names []string, out *result) (string, bool) {
	if recorded != "" {
		if validJobPrefix(recorded) {
			return recorded, true
		}
		out.unread("the record names no prefix of the build service's Job names (%s): %q", jobPrefixRule, recorded)
		return "", false
	}
	var prefixes []string
	for _, name := range names {
		if m := prefixedJob.FindStringSubmatch(name); m != nil && !slices.Contains(prefixes, m[1]) {
			prefixes = append(prefixes, m[1])
		}
	}
	slices.Sort(prefixes)
	switch len(prefixes) {
	case 0:
		return "", true
	case 1:
		return prefixes[0], true
	}
	out.unread("the build service's Job names give %d prefixes, %s, and no --job-prefix names one", len(prefixes), strings.Join(prefixes, " and "))
	return "", false
}

func buildJobScheme(prefix string) string {
	if prefix == "" {
		prefix = "<prefix>"
	}
	return prefix + "<8 hex>-<push n>-<6 lowercase alphanumerics>-plan or -p<i>, exactly or with the 5-character suffix generateName adds"
}

func buildJobNamed(prefix string) func(string) bool {
	if prefix == "" {
		return func(string) bool { return false }
	}
	return regexp.MustCompile(`^` + regexp.QuoteMeta(prefix) + buildJobTail).MatchString
}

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

func truncatedCreates(namespace, principal string) string {
	filter := "labels." + strconv.Quote(auditJobNameLabel) + ":* AND labels." + strconv.Quote(auditJobUIDLabel) + ":*"
	if principal != "" {
		filter = "protoPayload.authenticationInfo.principalEmail=" + strconv.Quote(principal)
	}
	return "(protoPayload.resourceName=" + strconv.Quote(strings.TrimSuffix(jobResource(namespace, ""), "/")) +
		" AND protoPayload.methodName=" + strconv.Quote(auditJobCreate) +
		" AND labels." + strconv.Quote(auditTruncatedLabel) + `="true" AND ` + filter + ")"
}

func jobResource(namespace, job string) string {
	return "batch/v1/namespaces/" + namespace + "/jobs/" + job
}

func collectAuditEntries(ctx context.Context, project, filter string) ([]json.RawMessage, error) {
	limit := 5 * requestTimeout
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	args := []string{"logging", "read", filter, "--project=" + project, "--format=json"}
	out, err := runCommand(ctx, "gcloud", args...)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("gcloud logging read in project %s: no answer within %s", project, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("gcloud logging read in project %s: %w", project, err)
	}
	entries, g := readCloudAuditEntries("gcloud logging read in project "+project, out)
	if len(g) > 0 {
		return nil, fmt.Errorf("%s: %s %s", g[0].source, g[0].path, g[0].reason)
	}
	b, err := json.Marshal(entries)
	if err != nil {
		return nil, err
	}
	rows, _, err := listPageRows("the manager's audit log", "", b)
	return rows, err
}

func quoteAll(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = strconv.Quote(v)
	}
	return strings.Join(quoted, " OR ")
}

type ownJobsRecord struct {
	Cluster        string            `json:"cluster"`
	Project        string            `json:"project"`
	Namespace      string            `json:"namespace"`
	Principal      string            `json:"principal"`
	ForeignJob     string            `json:"foreign_job"`
	OwnJob         string            `json:"own_job"`
	OwnJobToCancel string            `json:"own_job_to_cancel"`
	JobPrefix      string            `json:"job_prefix,omitempty"`
	Filter         string            `json:"filter,omitempty"`
	Entries        []json.RawMessage `json:"entries"`
}

func collectOwnJobs(ctx context.Context, c *apiClient, o options, r *ownJobsRecord) error {
	r.Cluster, r.Project, r.Namespace, r.Principal = o.cluster, o.project, o.namespace, o.principal
	r.ForeignJob, r.OwnJob, r.OwnJobToCancel, r.JobPrefix = o.foreignJob, o.ownJob, o.ownJobToCancel, o.jobPrefix
	resources := []string{jobResource(r.Namespace, r.ForeignJob), jobResource(r.Namespace, r.OwnJob), jobResource(r.Namespace, r.OwnJobToCancel)}
	until := c.clock.Now().UTC()
	since := until.Add(-24 * time.Hour)
	r.Filter = strings.Join([]string{
		`resource.type="k8s_cluster"`,
		"resource.labels.cluster_name=" + strconv.Quote(r.Cluster),
		"protoPayload.methodName=(" + quoteAll([]string{auditJobCreate, auditJobDelete}) + ")",
		"(protoPayload.resourceName=(" + quoteAll(resources) + ") OR " + truncatedCreates(r.Namespace, r.Principal) + ")",
		"timestamp>=" + strconv.Quote(since.Format(time.RFC3339Nano)),
		"timestamp<=" + strconv.Quote(until.Format(time.RFC3339Nano)),
	}, "\n")
	entries, err := collectAuditEntries(ctx, r.Project, r.Filter)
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
	if r.ForeignJob == r.OwnJob || r.ForeignJob == r.OwnJobToCancel {
		out.unread("the foreign Job must differ from both owned Jobs")
		return out
	}
	if r.OwnJob == r.OwnJobToCancel {
		out.unread("the Job to delete and the Job to cancel are one Job, %s: the run needs two distinct Jobs of Dispatch's", r.OwnJob)
		return out
	}
	own := []string{r.OwnJob, r.OwnJobToCancel}
	prefix, ok := buildJobPrefix(r.JobPrefix, own, &out)
	if !ok {
		return out
	}
	named := buildJobNamed(prefix)
	for _, job := range own {
		if !named(job) {
			out.unread("Dispatch's Job %s is not named as the build service names its Jobs, %s", job, buildJobScheme(prefix))
		}
	}
	if len(out.unknown) > 0 {
		return out
	}
	entries, auditGaps := readAuditEntries("the manager's audit log", r.Entries)
	auditGaps.report(&out)
	if len(out.unknown) > 0 {
		return out
	}
	rows := map[string][]auditEntry{}
	var unattributed []auditEntry
	for _, e := range entries {
		id := e.identity(r.Namespace)
		if id.name == "" && e.Method == auditJobCreate && e.Labels[auditTruncatedLabel] == "true" &&
			auditNamespace(e.Resource) == r.Namespace && e.Principal == r.Principal {
			unattributed = append(unattributed, e)
		}
		if id.name != r.OwnJob && id.name != r.OwnJobToCancel && id.name != r.ForeignJob ||
			e.Method != auditJobCreate && e.Method != auditJobDelete {
			continue
		}
		if e.Principal == "" {
			out.unread("the audit log's row of Job %s (%s) names no principal", id.name, e)
		}
		e.UID = id.uid
		rows[id.name] = append(rows[id.name], e)
	}
	dispatch := r.Principal
	made := map[jobIdentity]time.Time{}
	for _, job := range own {
		created := false
		for _, e := range rows[job] {
			if e.Method != auditJobCreate || !e.succeeded() {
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
				id := jobIdentity{job, e.UID}
				if at := made[id]; at.IsZero() || e.Timestamp.Before(at) {
					made[id] = e.Timestamp
				}
			}
		}
		if !created {
			if len(unattributed) > 0 {
				out.unread("%s: no create of Dispatch's Job %s could be bound", unattributed[0].unattributedCreate(), job)
			} else {
				out.unread("the audit log shows no create of Dispatch's Job %s", job)
			}
		}
	}
	if len(out.unknown) > 0 {
		return out
	}
	var foreign []string
	for _, e := range rows[r.ForeignJob] {
		if e.Method != auditJobCreate || !e.succeeded() {
			continue
		}
		if e.UID == "" || e.Timestamp.IsZero() {
			out.unread("the audit log's create of the foreign Job %s (%s) names no Job uid or no time", r.ForeignJob, e)
		}
		if !slices.Contains(foreign, e.Principal) {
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
		if e.Method == auditJobDelete && e.Principal == dispatch {
			out.fail("Dispatch's principal %s sent a delete of the foreign Job %s (%s): R18 refuses that call and sends none", dispatch, r.ForeignJob, e)
		}
	}
	for _, job := range own {
		var tried []string
		var wrong []auditEntry
		deleted, unbound := false, false
		for _, e := range rows[job] {
			if e.Method != auditJobDelete || e.Principal != dispatch {
				continue
			}
			tried = append(tried, e.String())
			switch {
			case !e.succeeded():
			case e.UID == "" || e.Timestamp.IsZero():
				unbound = true
				out.unread("the audit log's successful delete of Dispatch's Job %s (%s) names no Job uid or no time", job, e)
			default:
				if at := made[jobIdentity{job, e.UID}]; !at.IsZero() && e.Timestamp.After(at) {
					deleted = true
				} else {
					wrong = append(wrong, e)
				}
			}
		}
		if deleted || unbound {
			for _, e := range wrong {
				out.fail("Dispatch's principal %s deleted Job %s (%s) without an earlier create of that Job UID by that principal", dispatch, job, e)
			}
		}
		if !deleted && !unbound {
			if len(tried) == 0 {
				tried = []string{"none"}
			}
			var instances []string
			for _, c := range rows[job] {
				if c.Method == auditJobCreate && c.succeeded() {
					instances = append(instances, fmt.Sprintf("uid %s, created at %s", c.UID, c.Timestamp.UTC().Format(time.RFC3339Nano)))
				}
			}
			out.fail("the audit log shows no successful delete of Dispatch's Job %s by %s of the Job it made (%s) after its create; its deletes by that principal: %s",
				job, dispatch, strings.Join(instances, "; "), strings.Join(tried, "; "))
		}
	}
	out.summary = append(out.summary, fmt.Sprintf("Dispatch's principal %s created %s and %s; the audit log holds %d rows of the three Jobs in %s on %s",
		dispatch, r.OwnJob, r.OwnJobToCancel, len(rows[r.ForeignJob])+len(rows[r.OwnJob])+len(rows[r.OwnJobToCancel]), r.Namespace, r.Cluster),
		fmt.Sprintf("the manager audit verifies calls that reached its API. Use TestMergeBotDeletesOnlyItsOwnJobs to verify Dispatch recorded refusals for foreign Jobs such as %s", r.ForeignJob))
	return out
}
