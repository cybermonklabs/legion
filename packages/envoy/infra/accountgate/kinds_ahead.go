package accountgate

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/sjawhar/envoy/infra/hubfile"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natsproof"
)

type keptProofs struct {
	proofs
	cluster
	hub         Hub
	ends, lacks bool
}

func (k keptProofs) Get(ctx context.Context) (natsproof.ConfigMap, error) {
	object, err := k.proofs.Get(ctx)
	if err != nil {
		return object, err
	}
	held, err := recordsOf(object.Data)
	if err != nil {
		return object, err
	}
	now, ahead := k.clock.Now(), held.ahead
	for _, program := range held.logins {
		ahead = appendAhead(ahead, program.last(), now)
	}
	var times []string
	for _, next := range ahead {
		if (k.ends || !next.Back) && next.At.Add(clocksApart).After(now) {
			times = append(times, next.Kind+" at "+clockText(next.At))
		}
	}
	if len(times) == 0 {
		return object, nil
	}
	if !k.ends {
		if fits, err := k.fits(ctx, object); err != nil || !fits {
			return object, err
		}
	}
	return object, k.refusal(strings.Join(times, ", "))
}

func (k keptProofs) fits(ctx context.Context, object natsproof.ConfigMap) (bool, error) {
	layout, stands := object.Data[natsproof.LayoutKey]
	if !stands {
		return false, nil
	}
	file, err := hubfile.Now(ctx, k.client, k.hub.Namespace, k.hub.StatefulSet)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	accounts, err := AccountsOf([]byte(file.AuthConf))
	return accounts == layout, err
}

func (k keptProofs) refusal(times string) error {
	const away = "take that time out of " + natslayout.KindsVariable + " first, in an update of each login program that has it"
	switch {
	case k.ends:
		return fmt.Errorf("the hub keeps its accounts while a kind of client is to move at a time that lies ahead (%s). Wait until it has come, or %s", times, away)
	case k.lacks:
		return fmt.Errorf("a kind of client changes over at a time that lies ahead (%s), and a server has another pod template than the StatefulSet's, or would come back with one. So the proof that each server runs the accounts of the hub's file would go before that time. To deploy the hub, %s", times, away)
	}
	return fmt.Errorf("a kind of client changes over at a time that lies ahead (%s), and this update of the hub would take the proof away that each server runs the accounts of the hub's file. Wait until the time has come, or %s", times, away)
}
