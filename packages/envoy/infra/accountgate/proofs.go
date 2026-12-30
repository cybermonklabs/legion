package accountgate

import (
	"context"
	"errors"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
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

// Withdraw takes the proofs of namespace's hub away, as natsproof.Withdraw does, before the hub's
// StatefulSet is written. Where there is no ConfigMap natsproof.ProofsConfigMap, no proof stands. It ends
// within a minute, also where the cluster does not answer.
func Withdraw(ctx context.Context, kubeconfig, namespace string, now clock.Clock) error {
	client, err := kubeclient.Open(kubeconfig)
	if err != nil {
		return err
	}
	bounded, cancel := now.WithTimeoutCause(ctx, withdrawBound, errWithdrawBound)
	defer cancel()
	err = withdraw(bounded, client, namespace)
	if cause := context.Cause(bounded); err != nil && cause != nil {
		err = cause
	}
	if err != nil {
		return fmt.Errorf("take the proofs of the hub's accounts out of the ConfigMap %s/%s, for which the account of this deploy needs get and update on it: %w", namespace, natsproof.ProofsConfigMap, err)
	}
	return nil
}

func withdraw(ctx context.Context, client kubernetes.Interface, namespace string) error {
	held := proofs{client.CoreV1().ConfigMaps(namespace)}
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error { return natsproof.Withdraw(ctx, held) })
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}
