package daemon

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/actorrequests"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
)

const actorOperatorsKey = "runtime.actors.operators"

// claimWriterTimeout bounds one request to the claim writer, which answers with a claim it made.
const claimWriterTimeout = 30 * time.Second

// actorOperators is what the operator route and a rescue use, read at boot from the block
// runtime.actors.operators: the admission of each request, by reviews in the block's cluster, and a
// rescue's claim writer and copy pod.
type actorOperators struct {
	caller actorrequests.Authenticator
	rescue *actors.Rescue
}

// readActorOperators builds the operator route's admission and a rescue's claim writer and copy
// from block, or answers nil when the config names no block.
func readActorOperators(block *config.ActorOperators) (*actorOperators, error) {
	if block == nil {
		return nil, nil
	}
	if err := actorrequests.CheckRescueCopy(block.RescueImage); err != nil {
		return nil, fmt.Errorf("%s: %w", actorOperatorsKey, err)
	}
	placements, err := rescuePlacementsOf(block.RescuePlacements)
	if err != nil {
		return nil, err
	}
	rc, _, err := restConfigOf(block.Kubeconfig, block.Context, actorOperatorsKey)
	if err != nil {
		return nil, err
	}
	kube, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("%s: the client of its cluster: %w", actorOperatorsKey, err)
	}
	claims, err := claimWriterClient(block.ClaimWriterCAFile)
	if err != nil {
		return nil, err
	}
	pods, err := actorrequests.RescuePods(rc)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", actorOperatorsKey, err)
	}
	copier := actorrequests.KubernetesCopy{Config: rc, Core: kube.CoreV1(), Pods: pods, Image: block.RescueImage}
	return &actorOperators{
		caller: actorrequests.KubernetesCaller(kube.AuthenticationV1().TokenReviews(), kube.AuthorizationV1().SubjectAccessReviews()),
		rescue: &actors.Rescue{
			Claims:     actorrequests.ClaimClient{Origin: block.ClaimWriter, HTTP: claims, TokenFile: block.ClaimTokenFile},
			Placements: placements,
			Copy:       copier.Copy,
			RemovePod:  copier.RemovePod,
		},
	}, nil
}

// rescuePlacementsOf is the rescue placement of each worker class that the block names, each one
// that a rescue pod can carry.
func rescuePlacementsOf(classes map[string]config.RescuePlacement) (actorrequests.Placements, error) {
	if len(classes) == 0 {
		return nil, fmt.Errorf("%s.rescue_placements names no worker class", actorOperatorsKey)
	}
	placements := make(actorrequests.Placements, len(classes))
	for class, c := range classes {
		placement := actorrequests.Placement{NodeSelector: maps.Clone(c.NodeSelector)}
		for _, t := range c.Tolerations {
			placement.Tolerations = append(placement.Tolerations, corev1.Toleration{
				Key: t.Key, Operator: corev1.TolerationOperator(t.Operator), Value: t.Value, Effect: corev1.TaintEffect(t.Effect),
			})
		}
		if err := placement.Check(); err != nil {
			return nil, fmt.Errorf("%s.rescue_placements.%s: %w", actorOperatorsKey, class, err)
		}
		placements[class] = placement
	}
	return placements, nil
}

// claimWriterClient is the claim writer's HTTPS client: it trusts only the roots in caFile when
// the block names one, and the system's roots otherwise. Its transport is its own, not a clone of
// http.DefaultTransport, which a process may replace with a transport of another type.
func claimWriterClient(caFile string) (*http.Client, error) {
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout: 90 * time.Second, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
	}
	if caFile != "" {
		bundle, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("read %s.claim_writer_ca_file: %w", actorOperatorsKey, err)
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(bundle) {
			return nil, fmt.Errorf("%s.claim_writer_ca_file %s holds no PEM certificate", actorOperatorsKey, caFile)
		}
		transport.TLSClientConfig.RootCAs = roots
	}
	return &http.Client{Transport: transport, Timeout: claimWriterTimeout}, nil
}

// operatorRoute is the handler of the operator route beside the worker stream: nil when the daemon
// serves its API without TLS, and so no worker stream, or the config names no operators block; the
// route over the daemon's actor runtime otherwise.
func operatorRoute(tlsEnabled bool, ops *actorOperators, rt runtime.Runtime, log *slog.Logger) (http.Handler, error) {
	if !tlsEnabled || ops == nil {
		return nil, nil
	}
	served, ok := rt.(actorrequests.Actors)
	if !ok {
		return nil, fmt.Errorf("%s is set, and the daemon's runtime %T serves no operator requests", actorOperatorsKey, rt)
	}
	return actorrequests.Handler(ops.caller, served, log)
}
