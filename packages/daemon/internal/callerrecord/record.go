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
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// Namespace is the namespace of every caller record. It is fixed: the gateway's reader, the
// cluster's grants and its admission policy name this namespace alone, so a record anywhere else
// counts for nothing.
const Namespace = "model-gateway-callers"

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

// shownErrors is how many errors one log line or one summary error names; the line gives the count
// of the rest, so a pass that fails for every caller writes a short line.
const shownErrors = 3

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

// NotDeployed reports whether err shows that the records are not deployed for this daemon: a 403
// Forbidden (no grant on the namespace yet, or none for this project), or a NotFound whose details
// name the kind namespaces (a create in a namespace that does not exist). The Writer's errors wrap
// the API error, so NotDeployed sees through them.
func NotDeployed(err error) bool {
	if err == nil {
		return false
	}
	if apierrors.IsForbidden(err) {
		return true
	}
	if !apierrors.IsNotFound(err) {
		return false
	}
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return false
	}
	details := status.Status().Details
	return details != nil && details.Kind == "namespaces"
}

// createRefusal is a create's error, with a NotFound that does not name the namespace given the
// namespace's details: a create makes its object, so the one thing it can find missing is the
// namespace. The API server names the namespace already; the mapping keeps NotDeployed true where a
// server or a proxy leaves the details out.
func createRefusal(err error) error {
	var status apierrors.APIStatus
	if !apierrors.IsNotFound(err) || NotDeployed(err) || !errors.As(err, &status) {
		return err
	}
	mapped := status.Status()
	mapped.Details = &metav1.StatusDetails{Name: Namespace, Kind: "namespaces"}
	return &apierrors.StatusError{ErrStatus: mapped}
}

// summary is nil for no errors, the error itself for one, and for more the count with the first
// shownErrors of them.
func summary(errs []error) error {
	switch len(errs) {
	case 0:
		return nil
	case 1:
		return errs[0]
	}
	shown := errs[:min(len(errs), shownErrors)]
	return fmt.Errorf("%d failures, the first %d: %w", len(errs), len(shown), errors.Join(shown...))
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

// Listed is a record the project's list found. It keeps the listed ConfigMap, so a pass updates or
// deletes it at the listed resourceVersion and UID with no read of its own.
type Listed struct {
	Record Record
	exact  bool
	object *corev1.ConfigMap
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

// Writer creates, updates, deletes and lists the records of one project in Namespace. It never
// writes or deletes a record whose project label or name is another project's.
type Writer struct {
	configMaps corev1client.ConfigMapInterface
	project    string
}

// NewWriter is the writer of project's records.
func NewWriter(client kubernetes.Interface, project string) (*Writer, error) {
	if client == nil {
		return nil, errors.New("caller records: no Kubernetes client")
	}
	if problems := validation.IsDNS1123Label(project); len(problems) > 0 {
		return nil, fmt.Errorf("caller records: project %q is not a lower-case project key a record's name can start with: %s", project, strings.Join(problems, "; "))
	}
	return &Writer{configMaps: client.CoreV1().ConfigMaps(Namespace), project: project}, nil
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
			Namespace, cm.Name, LabelProject, got, w.project)
	}
	return nil
}

// labels is the record's label set: exactly the contract's two labels, and no other.
func (w *Writer) labels() map[string]string {
	return map[string]string{LabelRecord: RecordVersion, LabelProject: w.project}
}

// holds reports whether cm is exactly rec's record as the contract and the admission policy
// define it: the two labels and no other, rec's data and no binaryData, and no annotations,
// finalizers or ownerReferences. A record with anything more is written again.
func (w *Writer) holds(cm *corev1.ConfigMap, rec Record) bool {
	return maps.Equal(cm.Labels, w.labels()) && maps.Equal(cm.Data, rec.data()) && len(cm.BinaryData) == 0 &&
		len(cm.Annotations) == 0 && len(cm.Finalizers) == 0 && len(cm.OwnerReferences) == 0
}

// object is rec's record as the writer sends it: the name, the namespace, the two labels and the
// data, and nothing else the admission policy refuses. Of current, the record it read or listed,
// it keeps only what an update needs: the UID and the resourceVersion.
func (w *Writer) object(name string, rec Record, current *corev1.ConfigMap) *corev1.ConfigMap {
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: Namespace, Labels: w.labels()},
		Data:       rec.data(),
	}
	if current != nil {
		cm.UID, cm.ResourceVersion = current.UID, current.ResourceVersion
	}
	return cm
}

// Put creates the caller's record, or updates it by name with the resourceVersion it read, so a
// write that another writer's change overtook is refused and made again from a fresh read.
func (w *Writer) Put(ctx context.Context, rec Record) (Outcome, error) {
	return w.put(ctx, rec, nil, false)
}

// PutOver writes rec over what the project's list found at rec's name, with no read first: held is
// that listed record, or nil when the list found none. It creates the record when the list found
// none, and else updates it at the listed resourceVersion. Only a 409 Conflict or an AlreadyExists,
// which mean the record changed after the list, sends it back to a read and a write, as Put does.
func (w *Writer) PutOver(ctx context.Context, rec Record, held *Listed) (Outcome, error) {
	if held == nil {
		return w.put(ctx, rec, nil, true)
	}
	if held.object == nil {
		return 0, errors.New("caller records: a listed record holds no listed object")
	}
	if name := Name(w.project, rec.Issuer, rec.UID); held.object.Name != name {
		return 0, fmt.Errorf("caller records: the listed %s/%s is not the record %s of the caller %s", Namespace, held.object.Name, name, rec.UID)
	}
	return w.put(ctx, rec, held.object, true)
}

// put writes rec. With seen, current is what the caller already read or listed at rec's name (nil
// for none), and the first try sends its write with no read; every later try reads first.
func (w *Writer) put(ctx context.Context, rec Record, current *corev1.ConfigMap, seen bool) (Outcome, error) {
	if err := rec.validate(); err != nil {
		return 0, err
	}
	name := Name(w.project, rec.Issuer, rec.UID)
	for attempt := 1; ; attempt++ {
		if !seen {
			read, err := w.configMaps.Get(ctx, name, metav1.GetOptions{})
			switch {
			case apierrors.IsNotFound(err):
				current = nil
			case err != nil:
				return 0, fmt.Errorf("caller records: read %s/%s: %w", Namespace, name, err)
			default:
				current = read
			}
		}
		seen = false
		if current == nil {
			_, err := w.configMaps.Create(ctx, w.object(name, rec, nil), metav1.CreateOptions{})
			switch {
			case err == nil:
				return Created, nil
			case apierrors.IsAlreadyExists(err) && attempt < putAttempts:
				continue
			}
			return 0, fmt.Errorf("caller records: create %s/%s: %w", Namespace, name, createRefusal(err))
		}
		if err := w.owns(current); err != nil {
			return 0, err
		}
		if w.holds(current, rec) {
			return Unchanged, nil
		}
		_, err := w.configMaps.Update(ctx, w.object(name, rec, current), metav1.UpdateOptions{})
		switch {
		case err == nil:
			return Updated, nil
		case apierrors.IsConflict(err) && attempt < putAttempts:
			continue
		}
		return 0, fmt.Errorf("caller records: update %s/%s at resourceVersion %s: %w", Namespace, name, current.ResourceVersion, err)
	}
}

// Delete deletes the record of key, if one stands. It reports whether it deleted one.
func (w *Writer) Delete(ctx context.Context, key runtime.CallerKey) (bool, error) {
	return w.DeleteNamed(ctx, Name(w.project, key.Issuer, key.UID))
}

// DeleteNamed deletes the project's record of that name, if one stands, with the UID and
// resourceVersion it read as preconditions. It refuses a name or a record of another project.
func (w *Writer) DeleteNamed(ctx context.Context, name string) (bool, error) {
	return w.deleteNamed(ctx, name, nil)
}

// DeleteListed deletes a record the project's list found, with the listed UID and resourceVersion
// as preconditions and no read first. Only a 409 Conflict, which means the record changed after the
// list, sends it back to a read and a delete, as DeleteNamed does.
func (w *Writer) DeleteListed(ctx context.Context, held Listed) (bool, error) {
	if held.object == nil {
		return false, errors.New("caller records: a listed record holds no listed object")
	}
	return w.deleteNamed(ctx, held.object.Name, held.object)
}

// deleteNamed deletes the record of that name. With current, the first try deletes at its UID and
// resourceVersion with no read; every later try reads first.
func (w *Writer) deleteNamed(ctx context.Context, name string, current *corev1.ConfigMap) (bool, error) {
	if !strings.HasPrefix(name, w.project+"-") {
		return false, fmt.Errorf("caller records: %s/%s is not named for project %q; the daemon deletes no record of another project", Namespace, name, w.project)
	}
	for attempt := 1; ; attempt++ {
		if current == nil {
			read, err := w.configMaps.Get(ctx, name, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			if err != nil {
				return false, fmt.Errorf("caller records: read %s/%s: %w", Namespace, name, err)
			}
			current = read
		}
		if err := w.owns(current); err != nil {
			return false, err
		}
		uid, version := current.UID, current.ResourceVersion
		current = nil
		err := w.configMaps.Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &version}})
		switch {
		case err == nil:
			return true, nil
		case apierrors.IsNotFound(err):
			return false, nil
		case apierrors.IsConflict(err) && attempt < putAttempts:
			continue
		}
		return false, fmt.Errorf("caller records: delete %s/%s at resourceVersion %s: %w", Namespace, name, version, err)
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
			return nil, fmt.Errorf("caller records: list %s with %s: %w", Namespace, opts.LabelSelector, err)
		}
		for i := range page.Items {
			cm := &page.Items[i]
			if w.owns(cm) != nil || cm.Labels[LabelRecord] != RecordVersion || !strings.HasPrefix(cm.Name, w.project+"-") {
				continue
			}
			rec := Record{Issuer: cm.Data[KeyIssuer], UID: cm.Data[KeyUID], Class: cm.Data[KeyClass], Issue: cm.Data[KeyIssue]}
			listed[cm.Name] = Listed{Record: rec, exact: w.holds(cm, rec) && cm.Name == Name(w.project, rec.Issuer, rec.UID), object: cm}
		}
		if page.Continue == "" {
			return listed, nil
		}
		opts.Continue = page.Continue
	}
}

// Sweep deletes every record of the project: it lists them by the project's selector and deletes
// each with the listed UID and resourceVersion as preconditions. It makes one pass; a record that
// changed after the list is read and deleted again, and nothing else is tried twice. It stops at
// the first error that shows the records are not deployed (NotDeployed), and its error names the
// count of failed deletes and the first few. A daemon that no longer writes records sweeps them at
// its boot, so no record it left behind outlives its caller's class.
func (w *Writer) Sweep(ctx context.Context) (int, error) {
	listed, err := w.List(ctx)
	if err != nil {
		return 0, err
	}
	deleted := 0
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(listed)) {
		gone, err := w.DeleteListed(ctx, listed[name])
		if err != nil {
			if NotDeployed(err) {
				return deleted, err
			}
			errs = append(errs, err)
			continue
		}
		if gone {
			deleted++
		}
	}
	return deleted, summary(errs)
}
