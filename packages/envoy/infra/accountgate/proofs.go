package accountgate

import (
	"context"
	"errors"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/util/retry"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/internal/kubeclient"
	"github.com/sjawhar/envoy/natsproof"
)

const (
	fieldManager  = "envoy-infra"
	withdrawBound = time.Minute
)

var errWithdrawBound = errors.New("the cluster did not answer within a minute")

type proofs struct {
	configMaps typedcorev1.ConfigMapInterface
}

func (p proofs) Get(ctx context.Context) (natsproof.ConfigMap, error) {
	held, err := p.configMaps.Get(ctx, natsproof.ProofsConfigMap, metav1.GetOptions{})
	if err != nil {
		return natsproof.ConfigMap{}, kubeclient.WithoutAddress(err)
	}
	return natsproof.ConfigMap{Version: held.ResourceVersion, Data: held.Data}, nil
}

func (p proofs) Update(ctx context.Context, object natsproof.ConfigMap) (natsproof.ConfigMap, error) {
	held, err := p.configMaps.Get(ctx, natsproof.ProofsConfigMap, metav1.GetOptions{})
	if err != nil {
		return natsproof.ConfigMap{}, kubeclient.WithoutAddress(err)
	}
	held.ResourceVersion, held.Data = object.Version, object.Data
	held, err = p.configMaps.Update(ctx, held, metav1.UpdateOptions{FieldManager: fieldManager})
	if err != nil {
		return natsproof.ConfigMap{}, kubeclient.WithoutAddress(err)
	}
	return natsproof.ConfigMap{Version: held.ResourceVersion, Data: held.Data}, nil
}

// Withdraw takes the proofs of a hub away, as natsproof.Withdraw does, before its StatefulSet is written.
// accounts is Request.Accounts of the file that this write gives it. Where there is no ConfigMap
// natsproof.ProofsConfigMap, no proof stands. It ends within a minute, also where the cluster does not
// answer.
//
// It refuses, and takes nothing away, while a kind of client changes over at a time that lies ahead, in a
// running copy of a login program at the last TimesLook or in what one was last let go with, and the proof
// of the file that the hub still has stands. Beside such a time for either way it refuses a file without
// accounts, whether a proof stands or not.
func Withdraw(ctx context.Context, kubeconfig, namespace, statefulSet, accounts string, now clock.Clock) error {
	client, err := kubeclient.Open(kubeconfig)
	if err != nil {
		return err
	}
	bounded, cancel := now.WithTimeoutCause(ctx, withdrawBound, errWithdrawBound)
	defer cancel()
	kept := keptProofs{
		proofs: proofs{client.CoreV1().ConfigMaps(namespace)}, cluster: cluster{client, now},
		hub: Hub{Namespace: namespace, StatefulSet: statefulSet}, ends: accounts == NoAccounts,
	}
	if err = withdraw(bounded, kept); err == nil {
		return nil
	}
	if cause := context.Cause(bounded); cause != nil {
		err = cause
	}
	return fmt.Errorf("take the proofs of the hub's accounts out of the ConfigMap %s/%s, for which the account of this deploy needs get and update on it: %w", namespace, natsproof.ProofsConfigMap, err)
}

func withdraw(ctx context.Context, held natsproof.Proofs) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error { return natsproof.Withdraw(ctx, held) })
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}
