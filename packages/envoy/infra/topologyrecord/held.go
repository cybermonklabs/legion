package topologyrecord

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
)

// ErrHoldEnded is an end that wrote nothing because the run's own hold no longer stands.
var ErrHoldEnded = errors.New("the run's hold no longer stands, so the run wrote no end to the record")

// Held is a held run in the record, a run of `streams update` inside a writer hold. A nil Held, the
// one of a run with no target, records nothing.
type Held struct {
	run    Run
	stands func(context.Context) (bool, error)
}

// HeldKeys are what the record keeps of the last held run that ended passed or refused, whatever
// topology run follows it: the deployment gives the topology Job the recorded lane key and session
// age, not the committed ones, until a held run has recorded those.
type HeldKeys struct {
	// Lanes says the run was given --lanes. Without it the recorded key stays as it is.
	Lanes bool
	// SessionMaxAge is the session bucket's age the run applied. A run that applied none, as one
	// that refused the age, gives 0, and the recorded age stays as it is.
	SessionMaxAge time.Duration
}

// StartHeld writes the first write of a held run to the ConfigMap target through client: a fresh run
// id and digest, and no result. It keeps every other key, the Job's and the last held run's among
// them. A held run calls it inside its hold, before it changes the hub. End asks stands whether that
// hold still stands: the hold's row is held under the run's own hold id. A released row keeps the id
// of the hold it ended, so the id alone does not say so. With target nil (ParseTarget) StartHeld
// reads and writes nothing, and client and stands can be nil.
func StartHeld(ctx context.Context, client kubernetes.Interface, target *Name, digest string, stands func(context.Context) (bool, error)) (*Held, error) {
	if target == nil {
		return nil, nil
	}
	if client == nil {
		return nil, fmt.Errorf("no Kubernetes client to write the record %s with", target)
	}
	if stands == nil {
		return nil, fmt.Errorf("no read of the run's hold to write the record %s under", target)
	}
	held := &Held{run: NewRun(FromClient(*target, client)), stands: stands}
	if err := onConflict(func() error { return held.run.Start(ctx, digest, nil) }); err != nil {
		return nil, err
	}
	return held, nil
}

// End writes how the run ended, o, and its keys, on the version it read, and reads and writes again
// where another write overtook it. Where another run's id stands, that later run owns the shared
// keys: End then writes its own keys alone and reports superseded. It writes though ctx has ended,
// so a stopped command records its end.
//
// An end that did not fail is written only while the run's hold stands, so that a run whose hold a
// takeover ended puts no older age over a later run's. Otherwise End writes nothing and answers
// ErrHoldEnded, or the error of a hold it could not read. Each try reads the hold after the record:
// a later held run starts only once this hold has ended, so that run's write either follows an end
// the hold's read shows or overtakes this update. An end that failed writes no keys, since the
// settings it applied are not known, and does not read the hold.
func (h *Held) End(ctx context.Context, o Outcome, keys HeldKeys) (superseded bool, err error) {
	if h == nil {
		return false, nil
	}
	ctx = context.WithoutCancel(ctx)
	failed := len(o.Failures) > 0
	err = onConflict(func() error {
		object, err := h.run.ConfigMap.Read(ctx)
		if err != nil {
			return err
		}
		superseded = object.Data[runIDKey] != h.run.ID
		data := maps.Clone(object.Data)
		if !superseded {
			data = endData(data, o)
		}
		if !failed {
			data = keys.set(data)
		}
		if maps.Equal(data, object.Data) {
			return nil
		}
		if !failed {
			standing, err := h.stands(ctx)
			if err != nil {
				return fmt.Errorf("read whether the run's hold stands, without which the run writes no end to the record: %w", err)
			}
			if !standing {
				return ErrHoldEnded
			}
		}
		object.Data = data
		return h.run.ConfigMap.Write(ctx, object)
	})
	return superseded, err
}

func (k HeldKeys) set(data map[string]string) map[string]string {
	if data == nil {
		data = map[string]string{}
	}
	if k.Lanes {
		data[lanesKey] = "on"
	}
	if k.SessionMaxAge > 0 {
		data[sessionMaxAgeKey] = k.SessionMaxAge.String()
	}
	return data
}

func onConflict(write func() error) error {
	return retry.OnError(retry.DefaultRetry, func(err error) bool { return errors.Is(err, ErrConflict) }, write)
}
