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

// Held is a held run in the record, a run of `streams update` inside a writer hold. A nil Held, the
// one of a run with no target, records nothing.
type Held struct{ run Run }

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
// them. A held run calls it inside its hold, before it changes the hub. With target nil
// (ParseTarget) it reads and writes nothing, and client can be nil.
func StartHeld(ctx context.Context, client kubernetes.Interface, target *Name, digest string) (*Held, error) {
	if target == nil {
		return nil, nil
	}
	if client == nil {
		return nil, fmt.Errorf("no Kubernetes client to write the record %s with", target)
	}
	held := &Held{run: NewRun(FromClient(*target, client))}
	if err := onConflict(func() error { return held.run.Start(ctx, digest, nil) }); err != nil {
		return nil, err
	}
	return held, nil
}

// End writes how the run ended, o, and its keys, on the version it read, and reads and writes again
// where another write overtook it. It writes no keys where o failed, whose applied settings are not
// known. Where another run's id stands, that later run owns the shared keys: End then writes its
// own keys alone and reports superseded. It writes though ctx has ended, so a stopped command
// records its end. A held run calls it inside its hold, whose exclusion of other held runs keeps
// one from writing its keys over a later one's.
func (h *Held) End(ctx context.Context, o Outcome, keys HeldKeys) (superseded bool, err error) {
	if h == nil {
		return false, nil
	}
	ctx = context.WithoutCancel(ctx)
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
		if len(o.Failures) == 0 {
			data = keys.set(data)
		}
		if maps.Equal(data, object.Data) {
			return nil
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
