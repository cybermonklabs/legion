// Package callerrecord writes the caller records that the model gateway reads for a call's class
// (dispatch://INFRA-9380/spec, `d-caller-record`): one ConfigMap for each caller that a Legion
// daemon runs, keyed by the issuer and UID of the caller's verified token, holding the caller's
// class and issue.
package callerrecord

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The contract's labels and data keys (version 1).
const (
	LabelRecord   = "model-gateway.theorem.dev/caller-record"
	RecordVersion = "v1"
	LabelProject  = "legion.dev/project"

	KeyIssuer = "issuer"
	KeyUID    = "uid"
	KeyClass  = "class"
	KeyIssue  = "issue"

	ClassHigh   = "high"
	ClassNormal = "normal"
)

const hashHex = 32

// putAttempts bounds the reads and writes of one Put or Delete that another writer's change of the
// same record refuses (409 Conflict, or AlreadyExists on a create).
const putAttempts = 5

const listPage = 500

// Name is the record's name for a caller: the project, a dash, and the first 32 hex characters of
// sha256 of the issuer, a newline and the UID. The name is a function of the key, so a writer finds
// its record with no list.
func Name(project, issuer, uid string) string {
	sum := sha256.Sum256([]byte(issuer + "\n" + uid))
	return project + "-" + hex.EncodeToString(sum[:])[:hashHex]
}

// ClassOf is the record's class value for a high or a normal caller.
func ClassOf(high bool) string {
	if high {
		return ClassHigh
	}
	return ClassNormal
}

// Record is the data of one caller's record.
type Record struct {
	Issuer string
	UID    string
	Class  string
	// Issue is the issue key the caller runs, empty for the project's controller.
	Issue string
}

// Key is the caller key the record is for.
func (r Record) Key() runtime.CallerKey { return runtime.CallerKey{Issuer: r.Issuer, UID: r.UID} }

func (r Record) data() map[string]string {
	data := map[string]string{KeyIssuer: r.Issuer, KeyUID: r.UID, KeyClass: r.Class}
	if r.Issue != "" {
		data[KeyIssue] = r.Issue
	}
	return data
}

func (r Record) validate() error {
	switch {
	case r.Issuer == "" || strings.TrimSpace(r.Issuer) != r.Issuer:
		return fmt.Errorf("a caller record's issuer %q is empty or carries whitespace", r.Issuer)
	case r.UID == "" || strings.TrimSpace(r.UID) != r.UID:
		return fmt.Errorf("a caller record's uid %q is empty or carries whitespace", r.UID)
	case r.Class != ClassHigh && r.Class != ClassNormal:
		return fmt.Errorf("a caller record's class %q is neither %s nor %s", r.Class, ClassHigh, ClassNormal)
	case strings.TrimSpace(r.Issue) != r.Issue:
		return fmt.Errorf("a caller record's issue %q carries whitespace", r.Issue)
	}
	return nil
}

// Listed is a record the project's list found.
type Listed struct {
	Record Record
	exact  bool
}

// Is reports whether the listed record holds exactly rec's data and no other.
func (l Listed) Is(rec Record) bool { return l.exact && l.Record == rec }

// Outcome is what a Put did.
type Outcome int

const (
	Unchanged Outcome = iota + 1
	Created
	Updated
)

func (o Outcome) String() string {
	switch o {
	case Unchanged:
		return "unchanged"
	case Created:
		return "created"
	case Updated:
		return "updated"
	}
	return fmt.Sprintf("Outcome(%d)", int(o))
}

// Writer creates, updates, deletes and lists the records of one project in one namespace. It never
// writes or deletes a record whose project label or name is another project's.
type Writer struct {
	configMaps corev1client.ConfigMapInterface
	namespace  string
	project    string
}

// NewWriter is the writer of project's records in namespace.
func NewWriter(client kubernetes.Interface, namespace, project string) (*Writer, error) {
	if client == nil {
		return nil, errors.New("caller records: no Kubernetes client")
	}
	if problems := validation.IsDNS1123Label(namespace); len(problems) > 0 {
		return nil, fmt.Errorf("caller records: namespace %q: %s", namespace, strings.Join(problems, "; "))
	}
	if problems := validation.IsDNS1123Label(project); len(problems) > 0 {
		return nil, fmt.Errorf("caller records: project %q is not a lower-case project key a record's name can start with: %s", project, strings.Join(problems, "; "))
	}
	return &Writer{configMaps: client.CoreV1().ConfigMaps(namespace), namespace: namespace, project: project}, nil
}

// Project is the project whose records the writer writes.
func (w *Writer) Project() string { return w.project }

// Selector is the label selector of the project's records.
func (w *Writer) Selector() string {
	return LabelRecord + "=" + RecordVersion + "," + LabelProject + "=" + w.project
}

func (w *Writer) owns(cm *corev1.ConfigMap) error {
	if got := cm.Labels[LabelProject]; got != w.project {
		return fmt.Errorf("caller records: %s/%s carries %s=%q, not this project's %q; the daemon writes no record of another project",
			w.namespace, cm.Name, LabelProject, got, w.project)
	}
	return nil
}

func (w *Writer) holds(cm *corev1.ConfigMap, rec Record) bool {
	return cm.Labels[LabelRecord] == RecordVersion && len(cm.BinaryData) == 0 && maps.Equal(cm.Data, rec.data())
}

func (w *Writer) object(name string, rec Record, current *corev1.ConfigMap) *corev1.ConfigMap {
	var cm *corev1.ConfigMap
	if current == nil {
		cm = &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: w.namespace}}
	} else {
		cm = current.DeepCopy()
	}
	labels := maps.Clone(cm.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	labels[LabelRecord], labels[LabelProject] = RecordVersion, w.project
	cm.Labels, cm.Data, cm.BinaryData = labels, rec.data(), nil
	return cm
}

// Put creates the caller's record, or updates it by name with the resourceVersion it read, so a
// write that another writer's change overtook is refused and made again from a fresh read.
func (w *Writer) Put(ctx context.Context, rec Record) (Outcome, error) {
	if err := rec.validate(); err != nil {
		return 0, err
	}
	name := Name(w.project, rec.Issuer, rec.UID)
	for attempt := 1; ; attempt++ {
		current, err := w.configMaps.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			_, err = w.configMaps.Create(ctx, w.object(name, rec, nil), metav1.CreateOptions{})
			switch {
			case err == nil:
				return Created, nil
			case apierrors.IsAlreadyExists(err) && attempt < putAttempts:
				continue
			}
			return 0, fmt.Errorf("caller records: create %s/%s: %w", w.namespace, name, err)
		}
		if err != nil {
			return 0, fmt.Errorf("caller records: read %s/%s: %w", w.namespace, name, err)
		}
		if err := w.owns(current); err != nil {
			return 0, err
		}
		if w.holds(current, rec) {
			return Unchanged, nil
		}
		_, err = w.configMaps.Update(ctx, w.object(name, rec, current), metav1.UpdateOptions{})
		switch {
		case err == nil:
			return Updated, nil
		case apierrors.IsConflict(err) && attempt < putAttempts:
			continue
		}
		return 0, fmt.Errorf("caller records: update %s/%s at resourceVersion %s: %w", w.namespace, name, current.ResourceVersion, err)
	}
}

// Delete deletes the record of key, if one stands. It reports whether it deleted one.
func (w *Writer) Delete(ctx context.Context, key runtime.CallerKey) (bool, error) {
	return w.DeleteNamed(ctx, Name(w.project, key.Issuer, key.UID))
}

// DeleteNamed deletes the project's record of that name, if one stands, with the UID and
// resourceVersion it read as preconditions. It refuses a name or a record of another project.
func (w *Writer) DeleteNamed(ctx context.Context, name string) (bool, error) {
	if !strings.HasPrefix(name, w.project+"-") {
		return false, fmt.Errorf("caller records: %s/%s is not named for project %q; the daemon deletes no record of another project", w.namespace, name, w.project)
	}
	for attempt := 1; ; attempt++ {
		current, err := w.configMaps.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("caller records: read %s/%s: %w", w.namespace, name, err)
		}
		if err := w.owns(current); err != nil {
			return false, err
		}
		uid, version := current.UID, current.ResourceVersion
		err = w.configMaps.Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &version}})
		switch {
		case err == nil:
			return true, nil
		case apierrors.IsNotFound(err):
			return false, nil
		case apierrors.IsConflict(err) && attempt < putAttempts:
			continue
		}
		return false, fmt.Errorf("caller records: delete %s/%s at resourceVersion %s: %w", w.namespace, name, version, err)
	}
}

// List is every record of the project, by name: those that carry the record label and the
// project's label, and whose name starts with the project.
func (w *Writer) List(ctx context.Context) (map[string]Listed, error) {
	listed := map[string]Listed{}
	opts := metav1.ListOptions{LabelSelector: w.Selector(), Limit: listPage}
	for {
		page, err := w.configMaps.List(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("caller records: list %s with %s: %w", w.namespace, opts.LabelSelector, err)
		}
		for i := range page.Items {
			cm := &page.Items[i]
			if w.owns(cm) != nil || cm.Labels[LabelRecord] != RecordVersion || !strings.HasPrefix(cm.Name, w.project+"-") {
				continue
			}
			rec := Record{Issuer: cm.Data[KeyIssuer], UID: cm.Data[KeyUID], Class: cm.Data[KeyClass], Issue: cm.Data[KeyIssue]}
			listed[cm.Name] = Listed{Record: rec, exact: w.holds(cm, rec) && cm.Name == Name(w.project, rec.Issuer, rec.UID)}
		}
		if page.Continue == "" {
			return listed, nil
		}
		opts.Continue = page.Continue
	}
}
