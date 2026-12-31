// Package callerrecord writes the caller records that the model gateway reads for a call's class
// (https://dispatch.theorem.dev/issues/INFRA-9380, spec `d-caller-record`): one ConfigMap for each
// Legion project, `<project>-callers`, that lists every caller the project's daemon runs, each keyed
// by the issuer and UID of the caller's verified token, with its class and its issue.
package callerrecord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
)

// Namespace is the namespace of every project's caller record. It is fixed: the gateway's reader
// and the cluster's grants name this namespace alone.
const Namespace = "model-gateway-callers"

// The contract's labels, data keys and classes (record version v1, contract version 3).
const (
	LabelRecord   = "model-gateway.theorem.dev/caller-record"
	RecordVersion = "v1"
	LabelProject  = "legion.dev/project"

	KeyCallers   = "callers"
	KeyWrittenAt = "writtenAt"

	ClassHigh   = "high"
	ClassNormal = "normal"
)

// maxCallersBytes bounds the encoded callers array: a ConfigMap holds at most 1 MiB, and the
// object's other bytes are far fewer than the room this leaves.
const maxCallersBytes = 1<<20 - 16<<10

// ObjectName is the name of project's caller record: the project and `-callers`. The name is fixed,
// so the deployment makes the object and the daemon's grant names it alone.
func ObjectName(project string) string { return project + "-callers" }

// ClassOf is an entry's class value for a high or a normal caller.
func ClassOf(high bool) string {
	if high {
		return ClassHigh
	}
	return ClassNormal
}

// NotDeployed reports whether err shows that the record is not deployed for this daemon: a 403
// Forbidden (no grant on the object yet), or a NotFound (the deployment has not made the object or
// its namespace, and the daemon makes neither). The Writer's errors wrap the API error, so
// NotDeployed sees through them.
func NotDeployed(err error) bool {
	return err != nil && (apierrors.IsForbidden(err) || apierrors.IsNotFound(err))
}

// Entry is one caller in the record's callers array.
type Entry struct {
	Issuer string `json:"issuer"`
	UID    string `json:"uid"`
	Class  string `json:"class"`
	// Issue is the issue key the caller runs, empty (and absent from the JSON) for the project's
	// controller.
	Issue string `json:"issue,omitempty"`
}

func (e Entry) validate() error {
	switch {
	case e.Issuer == "" || strings.TrimSpace(e.Issuer) != e.Issuer:
		return fmt.Errorf("a caller entry's issuer %q is empty or carries whitespace", e.Issuer)
	case e.UID == "" || strings.TrimSpace(e.UID) != e.UID:
		return fmt.Errorf("a caller entry's uid %q is empty or carries whitespace", e.UID)
	case e.Class != ClassHigh && e.Class != ClassNormal:
		return fmt.Errorf("a caller entry's class %q is neither %s nor %s", e.Class, ClassHigh, ClassNormal)
	case strings.TrimSpace(e.Issue) != e.Issue:
		return fmt.Errorf("a caller entry's issue %q carries whitespace", e.Issue)
	}
	return nil
}

// Encode is the callers value of entries: a JSON array sorted by issuer and then UID, `[]` for none.
func Encode(entries []Entry) (string, error) {
	sorted := slices.Clone(entries)
	if sorted == nil {
		sorted = []Entry{}
	}
	for _, e := range sorted {
		if err := e.validate(); err != nil {
			return "", err
		}
	}
	slices.SortFunc(sorted, func(a, b Entry) int {
		if c := strings.Compare(a.Issuer, b.Issuer); c != 0 {
			return c
		}
		return strings.Compare(a.UID, b.UID)
	})
	encoded, err := json.Marshal(sorted)
	if err != nil {
		return "", err
	}
	if len(encoded) > maxCallersBytes {
		return "", fmt.Errorf("the callers array of %d callers is %d bytes, more than the %d a ConfigMap holds", len(sorted), len(encoded), maxCallersBytes)
	}
	return string(encoded), nil
}

// Writer reads and writes the caller record of one project, `<project>-callers` in Namespace. The
// deployment makes the object; the writer only reads it and updates it at the resourceVersion it
// read, so it needs get and update on that one name.
type Writer struct {
	configMaps corev1client.ConfigMapInterface
	project    string
}

// NewWriter is the writer of project's caller record.
func NewWriter(client kubernetes.Interface, project string) (*Writer, error) {
	if client == nil {
		return nil, errors.New("caller records: no Kubernetes client")
	}
	if problems := validation.IsDNS1123Label(project); len(problems) > 0 {
		return nil, fmt.Errorf("caller records: project %q is not a lower-case project key an object's name can start with: %s", project, strings.Join(problems, "; "))
	}
	return &Writer{configMaps: client.CoreV1().ConfigMaps(Namespace), project: project}, nil
}

// Project is the project whose record the writer writes.
func (w *Writer) Project() string { return w.project }

// Name is the name of the project's record.
func (w *Writer) Name() string { return ObjectName(w.project) }

// Read is the project's record as the API holds it now.
func (w *Writer) Read(ctx context.Context) (*corev1.ConfigMap, error) {
	cm, err := w.configMaps.Get(ctx, w.Name(), metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("caller records: read %s/%s: %w", Namespace, w.Name(), err)
	}
	return cm, nil
}

// Write updates read, the record as a Read returned it, to hold exactly callers and writtenAt at,
// with read's resourceVersion, so a write that another writer's change overtook is refused with a
// 409 Conflict. It keeps the object's other metadata as the deployment made it, and sets the two
// labels the gateway's reader selects by.
func (w *Writer) Write(ctx context.Context, read *corev1.ConfigMap, callers string, at time.Time) (*corev1.ConfigMap, error) {
	if read == nil || read.Name != w.Name() {
		return nil, fmt.Errorf("caller records: the write of %s/%s needs the object a read returned", Namespace, w.Name())
	}
	cm := read.DeepCopy()
	labels := maps.Clone(cm.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	labels[LabelRecord], labels[LabelProject] = RecordVersion, w.project
	cm.Labels = labels
	cm.Data = map[string]string{KeyCallers: callers, KeyWrittenAt: at.UTC().Format(time.RFC3339)}
	cm.BinaryData = nil
	written, err := w.configMaps.Update(ctx, cm, metav1.UpdateOptions{})
	if err != nil {
		return nil, fmt.Errorf("caller records: write %s/%s: %w", Namespace, w.Name(), err)
	}
	return written, nil
}
