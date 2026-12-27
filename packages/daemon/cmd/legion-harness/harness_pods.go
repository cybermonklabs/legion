package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/sjawhar/legion/daemon/internal/agentsession/gateway"
	"github.com/sjawhar/legion/daemon/internal/agentsession/hosttrust"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// The two credentials pod evidence needs, both read only from the configuration directory root
// owns (D30): a read-only Kubernetes kubeconfig that may get and watch Pods, and the DSN of the
// fencer login, which is the only login that may record a final state or write a pod_deleted
// fence.
const (
	hostKubeCredentials = hostConfigDir + "/kube_credentials"
	hostFencerDSNFile   = hostConfigDir + "/fencer_dsn"
)

// podEvidence is the service's pod-evidence wiring: a namespace to watch, a read-only client and
// the fencer's own log handle.
type podEvidence struct {
	namespace string
	client    kubernetes.Interface
	fencer    *sessionlog.PG
}

// loadPodEvidence reads both credentials. A harness with neither runs on a host and answers no
// pod question; a harness with one of the two is a configuration mistake and refuses to start,
// rather than serving a method it can only half answer.
func loadPodEvidence(ctx context.Context, namespace string) (*podEvidence, error) {
	kubePresent, err := trustedFilePresent(hostKubeCredentials)
	if err != nil {
		return nil, err
	}
	dsnPresent, err := trustedFilePresent(hostFencerDSNFile)
	if err != nil {
		return nil, err
	}
	switch {
	case !kubePresent && !dsnPresent:
		return nil, nil
	case !kubePresent:
		return nil, fmt.Errorf("%s names a fencer login but %s holds no cluster credentials", hostConfigDir, hostKubeCredentials)
	case !dsnPresent:
		return nil, fmt.Errorf("%s holds cluster credentials but no fencer login in %s", hostConfigDir, hostFencerDSNFile)
	case namespace == "":
		return nil, fmt.Errorf("pod evidence needs the namespace this harness runs in (harness.service.pod_namespace)")
	}
	config, err := clientcmd.BuildConfigFromFlags("", hostKubeCredentials)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", hostKubeCredentials, err)
	}
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("open the cluster client: %w", err)
	}
	dsn, err := os.ReadFile(hostFencerDSNFile)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", hostFencerDSNFile, err)
	}
	fencer, err := sessionlog.Open(ctx, strings.TrimSpace(string(dsn)), sessionlog.Config{})
	if err != nil {
		return nil, fmt.Errorf("open the log as the fencer: %w", err)
	}
	return &podEvidence{namespace: namespace, client: client, fencer: fencer}, nil
}

// trustedFilePresent reports whether the named configuration file is there, and refuses one
// anybody but root may write.
func trustedFilePresent(path string) (bool, error) {
	if _, err := os.Lstat(path); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("inspect %s: %w", path, err)
	}
	if err := hosttrust.CheckPath(path, 0); err != nil {
		return false, fmt.Errorf("%s: %w; only root may write the harness's credentials", path, err)
	}
	return true, nil
}

func (p *podEvidence) Close() {
	if p != nil && p.fencer != nil {
		p.fencer.Close()
	}
}

// pods is what the gateway serves verify_pod_deleted from.
func (p *podEvidence) pods() gateway.Pods {
	if p == nil {
		return gateway.Pods{}
	}
	return gateway.Pods{Reader: p, Fencer: p}
}

// Pod reads one pod. The service's credentials allow get and watch on Pods and nothing else.
func (p *podEvidence) Pod(ctx context.Context, namespace, name string) (*corev1.Pod, error) {
	return p.client.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
}

func (p *podEvidence) IncarnationPlacement(ctx context.Context, executorID string, incarnation uuid.UUID) (string, *sessionlog.PodPlacement, error) {
	return p.fencer.IncarnationPlacement(ctx, executorID, incarnation)
}

func (p *podEvidence) FinalState(ctx context.Context, uid string) (json.RawMessage, error) {
	return p.fencer.FinalState(ctx, uid)
}

func (p *podEvidence) RecordFinalState(ctx context.Context, uid string, object json.RawMessage) error {
	return p.fencer.RecordFinalState(ctx, uid, object)
}

func (p *podEvidence) FenceExecutor(ctx context.Context, f sessionlog.Fence) (int64, []uuid.UUID, error) {
	return p.fencer.FenceExecutor(ctx, f)
}

// watch records the final object of every pod deleted in this namespace, so a later verification
// has the evidence the log asks for. It only ever reads and watches; it deletes nothing.
func (p *podEvidence) watch(ctx context.Context) error {
	return gateway.WatchPodDeletions(ctx, func(ctx context.Context, version string) (watch.Interface, error) {
		return p.client.CoreV1().Pods(p.namespace).Watch(ctx, metav1.ListOptions{
			ResourceVersion: version, AllowWatchBookmarks: true,
		})
	}, p, 5*time.Second)
}
