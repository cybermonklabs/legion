package accountgate

import (
	"context"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/hubfile"
	"github.com/sjawhar/envoy/infra/internal/kubeclient"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsproof"
)

var errListenerMakesStreams = errors.New("the hub's own session listener makes the stream " + bus.Stream + " where its account lacks it, and nothing shows that each server runs the accounts of the hub's file, so a server could still run others. Set streamsOperatorMade to true. A listener without it is for a new hub, and for one that has accounts already, while the key " + natsproof.LayoutKey + " of the ConfigMap " + natsproof.ProofsConfigMap + " stands for its file")

// ListenerMayMakeStreams refuses a deploy that gives a hub that runs its first accounts beside a session
// listener of its own that makes the streams that it misses. In such a deploy the listener's account has no
// stream, and the listener starts before Gate compares. It passes a hub that had accounts before where the
// proof of them stands, and one of which no server ever ran another file: a hub that is not there yet, or
// whose StatefulSet has not changed since it was made. It asks for the hub as the deploy found it, so it
// comes before Withdraw. It ends within a minute.
func ListenerMayMakeStreams(ctx context.Context, kubeconfig, namespace, statefulSet string, now clock.Clock) error {
	client, err := kubeclient.Open(kubeconfig)
	if err != nil {
		return err
	}
	bounded, cancel := now.WithTimeoutCause(ctx, withdrawBound, errWithdrawBound)
	defer cancel()
	proven, err := accountsProven(bounded, client, namespace, statefulSet)
	if err != nil {
		if cause := context.Cause(bounded); cause != nil {
			err = cause
		}
		return fmt.Errorf("whether the listener of the hub %s/%s may make streams: %w", namespace, statefulSet, err)
	}
	if !proven {
		return errListenerMakesStreams
	}
	return nil
}

func accountsProven(ctx context.Context, client kubernetes.Interface, namespace, statefulSet string) (bool, error) {
	hub, err := kubeclient.StatefulSet(ctx, client, namespace, statefulSet)
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	file, err := hubfile.Of(ctx, client, hub)
	if err != nil {
		return false, err
	}
	accounts, err := AccountsOf([]byte(file.AuthConf))
	if err != nil || accounts == NoAccounts {
		return false, err
	}
	first, err := hubfile.ConfigMapName(statefulSet, []byte(file.AuthConf))
	if err != nil || hub.Generation == 1 && file.ConfigMap == first {
		return err == nil, err
	}
	held, err := proofs{client.CoreV1().ConfigMaps(namespace)}.Get(ctx)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("the ConfigMap %s/%s: %w", namespace, natsproof.ProofsConfigMap, err)
	}
	return accounts == held.Data[natsproof.LayoutKey], nil
}
