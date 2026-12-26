package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// BuildDeploy labels every Job the build manager creates, so a create can be attributed after
// Cloud Audit Logs truncate its response. The label names are the deployment's, one constant each.
const (
	auditJobNameLabel = "build-jobs/job-name"
	auditJobUIDLabel  = "build-jobs/job-uid"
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
	Metadata *auditMetadata `json:"metadata,omitempty"`
}

type auditMetadata struct {
	openObject
	Name string `json:"name,omitempty"`
	UID  string `json:"uid,omitempty"`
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
		create := auditCreate{At: row.Timestamp, InsertID: row.InsertID, Namespace: auditNamespace(row.Payload.ResourceName)}
		if row.Payload.Authentication != nil {
			create.Principal = row.Payload.Authentication.PrincipalEmail
		}
		create.Succeeded = row.Payload.Status == nil || row.Payload.Status.Code == 0
		if metadata := row.Payload.Response.metadata(); metadata != nil {
			create.Name, create.UID = metadata.Name, metadata.UID
		}
		if create.Name == "" {
			create.Name = row.Labels[auditJobNameLabel]
		}
		if create.UID == "" {
			create.UID = row.Labels[auditJobUIDLabel]
		}
		if namespace != "" && create.Namespace != namespace {
			continue
		}
		if create.Name == "" || create.UID == "" {
			out.Unattributed++
			continue
		}
		out.Creates = append(out.Creates, create)
	}
	repeated, duplicates := uniqueBy("creates", out.Creates, func(c auditCreate) string { return c.Name + "/" + c.UID })
	g = append(g, duplicates.from(source)...)
	_ = repeated
	return out, g.from(source)
}

func (r *auditResponse) metadata() *auditMetadata {
	if r == nil {
		return nil
	}
	return r.Metadata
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
