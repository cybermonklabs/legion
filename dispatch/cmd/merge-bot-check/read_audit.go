package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// BuildDeploy labels every Job the build manager creates, so a create can be attributed after
// Cloud Audit Logs truncate its response. The label names are the deployment's, one constant each.
const (
	auditJobNameLabel   = "build-jobs/job-name"
	auditJobUIDLabel    = "build-jobs/job-uid"
	auditTruncatedLabel = "audit.k8s.io/truncated"
)

const (
	auditJobCreate = "io.k8s.batch.v1.jobs.create"
	auditJobDelete = "io.k8s.batch.v1.jobs.delete"
)

// An auditRow is one Cloud Audit Logs entry. The entry is open: Google adds fields. Its identity,
// its method and its time are required, because a row without them attributes nothing.
type auditRow struct {
	openObject
	InsertID  string            `json:"insertId"`
	Timestamp time.Time         `json:"timestamp"`
	Labels    map[string]string `json:"labels,omitempty"`
	Payload   auditPayload      `json:"protoPayload"`
}

type auditPayload struct {
	openObject
	MethodName     string               `json:"methodName"`
	ResourceName   string               `json:"resourceName"`
	Authentication *auditAuthentication `json:"authenticationInfo,omitempty"`
	Status         *auditStatus         `json:"status,omitempty"`
	Response       *auditResponse       `json:"response,omitempty"`
}

type auditAuthentication struct {
	openObject
	PrincipalEmail string `json:"principalEmail"`
}

type auditStatus struct {
	openObject
	Code    int             `json:"code,omitempty"`
	Message string          `json:"message,omitempty"`
	Details json.RawMessage `json:"details,omitempty"`
}

type auditResponse struct {
	openObject
	Code     int            `json:"code,omitempty"`
	Metadata *auditMetadata `json:"metadata,omitempty"`
	Details  *auditMetadata `json:"details,omitempty"`
}

type auditMetadata struct {
	openObject
	Name string `json:"name,omitempty"`
	UID  string `json:"uid,omitempty"`
}

type auditEntry struct {
	Timestamp     time.Time         `json:"timestamp" strict:"optional"`
	InsertID      string            `json:"insert_id,omitempty"`
	Method        string            `json:"method"`
	Resource      string            `json:"resource"`
	Principal     string            `json:"principal" strict:"optional"`
	StatusCode    int               `json:"status_code"`
	StatusMessage string            `json:"status_message,omitempty"`
	ResponseCode  int               `json:"response_code,omitempty"`
	UID           string            `json:"uid,omitempty"`
	Labels        map[string]string `json:"labels,omitempty"`
}

type jobIdentity struct {
	name, uid string
}

func (e auditEntry) identity(namespace string) jobIdentity {
	name, named := strings.CutPrefix(e.Resource, jobResource(namespace, ""))
	if !named || strings.Contains(name, "/") {
		name = ""
	}
	if e.Method != auditJobCreate {
		return jobIdentity{name, e.UID}
	}
	labelName, labelUID := e.Labels[auditJobNameLabel], e.Labels[auditJobUIDLabel]
	if name == "" && e.Resource == strings.TrimSuffix(jobResource(namespace, ""), "/") && labelName != "" && labelUID != "" {
		name = labelName
	}
	if labelName != "" && labelName != name || labelUID != "" && e.UID != "" && labelUID != e.UID {
		return jobIdentity{name: name}
	}
	return jobIdentity{name, cmp.Or(e.UID, labelUID)}
}

func (e auditEntry) succeeded() bool {
	return e.StatusCode == 0 && (e.ResponseCode == 0 || e.ResponseCode/100 == 2)
}

func (e auditEntry) create(namespace string) auditCreate {
	id := e.identity(namespace)
	return auditCreate{Name: id.name, UID: id.uid, Principal: e.Principal, Namespace: namespace,
		At: e.Timestamp, InsertID: e.InsertID, Succeeded: e.succeeded()}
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

func (e auditEntry) unattributedCreate() string {
	return fmt.Sprintf("the audit log's create at %s by %s is truncated (%s) and carries no %s and %s labels, so it names no Job",
		e.Timestamp.UTC().Format(time.RFC3339Nano), e.Principal, auditTruncatedLabel, auditJobNameLabel, auditJobUIDLabel)
}

func readAuditEntries(source string, rows []json.RawMessage) ([]auditEntry, gaps) {
	return listRows[auditEntry](listPages{Source: source, Rows: rows}, false)
}

func readCloudAuditEntries(source string, raw []byte) ([]auditEntry, gaps) {
	rows, _, err := listPageRows(source, "", raw)
	if err != nil {
		return nil, gaps{{source: source, reason: "did not return a JSON list of log entries"}}
	}
	var g gaps
	out := make([]auditEntry, 0, len(rows))
	for i, raw := range rows {
		row, rowGaps := decodeStrict[auditRow](source, raw, false)
		g = append(g, rowGaps.under(fmt.Sprintf("entries[%d]", i))...)
		out = append(out, row.entry())
	}
	return out, g
}

func (row auditRow) entry() auditEntry {
	p := row.Payload
	e := auditEntry{Timestamp: row.Timestamp, InsertID: row.InsertID, Method: p.MethodName, Resource: p.ResourceName}
	for _, key := range []string{auditTruncatedLabel, auditJobNameLabel, auditJobUIDLabel} {
		if value, ok := row.Labels[key]; ok {
			if e.Labels == nil {
				e.Labels = map[string]string{}
			}
			e.Labels[key] = value
		}
	}
	if p.Authentication != nil {
		e.Principal = p.Authentication.PrincipalEmail
	}
	if p.Status != nil {
		e.StatusCode, e.StatusMessage = p.Status.Code, p.Status.Message
	}
	if p.Response != nil {
		e.ResponseCode = p.Response.Code
		if m := p.Response.Metadata; m != nil {
			e.UID = m.UID
			if m.Name != "" && e.Resource == strings.TrimSuffix(jobResource(auditNamespace(e.Resource), ""), "/") {
				e.Resource = jobResource(auditNamespace(e.Resource), m.Name)
			}
		}
		if d := p.Response.Details; d != nil {
			e.UID = cmp.Or(e.UID, d.UID)
		}
	}
	return e
}

// An auditCreate is a create the log attributes to one Job: the server's name for it and its UID.
type auditCreate struct {
	Name      string    `json:"name"`
	UID       string    `json:"uid"`
	Principal string    `json:"principal"`
	Namespace string    `json:"namespace"`
	At        time.Time `json:"at"`
	InsertID  string    `json:"insert_id"`
	Succeeded bool      `json:"succeeded"`
}

// auditReads is one audit read: the creates it could attribute and the rows it could not.
type auditReads struct {
	Creates      []auditCreate `json:"creates"`
	Unattributed int           `json:"unattributed"`
}

// An auditLogRead is one recorded audit read: the cluster it names and the rows the log gave.
type auditLogRead struct {
	closedObject
	Cluster   string            `json:"cluster"`
	Project   string            `json:"project"`
	Namespace string            `json:"namespace"`
	Entries   []json.RawMessage `json:"entries"`
}

// readAuditLog reads a recorded audit read: the envelope strictly, then its rows.
func readAuditLog(source string, raw []byte) (auditReads, gaps) {
	read, g := decodeStrict[auditLogRead](source, raw, true)
	if g.whole() {
		return auditReads{}, g
	}
	creates, rowGaps := readAuditCreates(source, read.Entries, read.Namespace)
	return creates, append(g, rowGaps...)
}

// readAuditCreates reads the create rows of one audit read. Only a row bound by BuildDeploy's
// labels, or one whose response metadata names the Job, attributes a create: the manager's log
// holds many truncated creates a minute from several principals, and reading them all makes every
// Job unknown. A row this read cannot attribute is counted, not spread: it makes UNKNOWN only a
// Job that has no attributed create of its own (bindAudit).
func readAuditCreates(source string, rows []json.RawMessage, namespace string) (auditReads, gaps) {
	var out auditReads
	var g gaps
	for i, raw := range rows {
		row, rowGaps := decodeStrict[auditRow](source, raw, false)
		at := fmt.Sprintf("entries[%d]", i)
		g = append(g, rowGaps.under(at)...)
		if row.Payload.MethodName != auditJobCreate {
			continue
		}
		entry := row.entry()
		rowNamespace := auditNamespace(entry.Resource)
		if namespace != "" && rowNamespace != namespace {
			continue
		}
		create := entry.create(rowNamespace)
		if create.Name == "" || create.UID == "" {
			out.Unattributed++
			continue
		}
		out.Creates = append(out.Creates, create)
	}
	_, duplicates := uniqueBy("creates", out.Creates, func(c auditCreate) jobIdentity { return jobIdentity{c.Name, c.UID} })
	return out, append(g, duplicates.from(source)...)
}

// auditNamespace reads the namespace of a resource name such as
// batch/v1/namespaces/builds/jobs/<name>.
func auditNamespace(resource string) string {
	parts := strings.Split(resource, "/")
	for i, part := range parts {
		if part == "namespaces" && i+1 < len(parts) {
			return parts[i+1]
		}
	}
	return ""
}
