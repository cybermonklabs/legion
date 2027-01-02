package logmove

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/infra/internal/kubeclient"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	listWait  = time.Second
	listLimit = 1 << 16
	// fieldManager must not begin with "kubectl": a Pulumi provider takes over what such a manager wrote, and
	// turns it back.
	fieldManager = "envoy-infra-log-move"
	// podsNote is the annotation of the stopped webhook listener that holds how many pods it had.
	podsNote = "envoy-infra-log-move/pods"
	// sessionUser begins the user of an agent's own connection. Agents have left the old servers before the
	// log moves, and one that is too old to leave stays there.
	sessionUser = "session/"
)

// Cluster is the World of a deployment: a Service that leads the log's name to one of the two sets of
// servers, the Deployment of the webhook listener, and the old servers' connections.
type Cluster struct {
	Kube      kubernetes.Interface
	Namespace string
	// Service is a Service of the type ExternalName, whose name leads to OldName before the switch and to
	// NewName after it.
	Service, OldName, NewName string
	// Webhooks is the Deployment of the webhook listener.
	Webhooks string
	// System is a connection to the old servers that may list and end their connections.
	System *nats.Conn
	// Health are the health pages of the new servers.
	Health []string
	// LeaveFor is how long connections to the old servers are ended, once every LeaveEvery. A program that
	// connects again can still be given their address by a name server that keeps an answer.
	LeaveFor, LeaveEvery time.Duration
	Say                  func(format string, args ...any)
}

func patch(change map[string]any) []byte {
	raw, err := json.Marshal(change)
	if err != nil {
		panic(err)
	}
	return raw
}

// Healthy requires each of the new servers to call itself healthy. A mirror that can not go on shows there.
func (c *Cluster) Healthy(ctx context.Context) error {
	for _, page := range c.Health {
		asked, cancel := context.WithTimeout(ctx, askWait)
		request, err := http.NewRequestWithContext(asked, http.MethodGet, page, http.NoBody)
		if err != nil {
			cancel()
			return err
		}
		answer, err := http.DefaultClient.Do(request)
		cancel()
		if err != nil {
			return err
		}
		_ = answer.Body.Close()
		if answer.StatusCode != http.StatusOK {
			return fmt.Errorf("%s answers %s", page, answer.Status)
		}
	}
	return nil
}

// Listener stops the webhook listener or starts it with the pods that it had, and waits until it is so. The
// number stands in the Deployment meanwhile, since the command that starts it can be another than the one that
// stopped it.
func (c *Cluster) Listener(ctx context.Context, on bool) error {
	deployments := c.Kube.AppsV1().Deployments(c.Namespace)
	stands, err := deployments.Get(ctx, c.Webhooks, metav1.GetOptions{})
	if err != nil {
		return kubeclient.WithoutAddress(err)
	}
	pods := int32(1)
	if stands.Spec.Replicas != nil {
		pods = *stands.Spec.Replicas
	}
	noted, stopped := stands.Annotations[podsNote]
	var change map[string]any
	switch {
	case on && stopped:
		had, err := strconv.ParseInt(noted, 10, 32)
		if err != nil {
			return fmt.Errorf("the annotation %s of the Deployment %s: %w", podsNote, c.Webhooks, err)
		}
		pods = int32(had)
		change = map[string]any{"metadata": map[string]any{"annotations": map[string]any{podsNote: nil}}, "spec": map[string]any{"replicas": pods}}
	case !on && !stopped:
		change = map[string]any{"metadata": map[string]any{"annotations": map[string]any{podsNote: strconv.Itoa(int(pods))}}, "spec": map[string]any{"replicas": 0}}
	}
	if !on {
		pods = 0
	}
	if change != nil {
		if _, err := deployments.Patch(ctx, c.Webhooks, types.MergePatchType, patch(change), metav1.PatchOptions{FieldManager: fieldManager}); err != nil {
			return kubeclient.WithoutAddress(err)
		}
	}
	for ; ; _ = pause(ctx, readPause) {
		if stands, err = deployments.Get(ctx, c.Webhooks, metav1.GetOptions{}); err != nil {
			return kubeclient.WithoutAddress(err)
		}
		if s := stands.Status; s.ObservedGeneration >= stands.Generation && s.Replicas == pods && s.ReadyReplicas == pods {
			return nil
		}
		if ctx.Err() != nil {
			return fmt.Errorf("the Deployment %s has %d pods of which %d are ready, and not %d", c.Webhooks, stands.Status.Replicas, stands.Status.ReadyReplicas, pods)
		}
	}
}

// Name leads the log's name to the new servers or to the old ones.
func (c *Cluster) Name(ctx context.Context, toNew bool) error {
	to := c.OldName
	if toNew {
		to = c.NewName
	}
	_, err := c.Kube.CoreV1().Services(c.Namespace).Patch(ctx, c.Service, types.MergePatchType, patch(map[string]any{"spec": map[string]any{"externalName": to}}), metav1.PatchOptions{FieldManager: fieldManager})
	return kubeclient.WithoutAddress(err)
}

type connection struct {
	ID   uint64 `json:"cid"`
	Name string `json:"name"`
	User string `json:"authorized_user"`
}

type listed struct {
	server string
	connection
}

// connections lists the programs on the old servers, without the agents and without this command.
func (c *Cluster) connections(ctx context.Context) ([]listed, error) {
	arriving, err := c.System.SubscribeSync(c.System.NewRespInbox())
	if err != nil {
		return nil, err
	}
	defer func() { _ = arriving.Unsubscribe() }()
	if err := c.System.PublishRequest(natsgrant.HoldCensusConnz, arriving.Subject, fmt.Appendf(nil, `{"auth":true,"limit":%d}`, listLimit)); err != nil {
		return nil, err
	}
	own, _ := c.System.GetClientID()
	var found []listed
	answered := 0
	for end := time.Now().Add(listWait); ; {
		waiting, cancel := context.WithDeadline(ctx, end)
		message, err := arriving.NextMsgWithContext(waiting)
		cancel()
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			if answered == 0 {
				return nil, errors.New("none of the old servers lists its connections")
			}
			return found, nil
		}
		if err != nil {
			return nil, err
		}
		var answer struct {
			Server struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"server"`
			Data struct {
				Connections []connection `json:"connections"`
			} `json:"data"`
		}
		if err := json.Unmarshal(message.Data, &answer); err != nil {
			return nil, err
		}
		answered++
		for _, held := range answer.Data.Connections {
			if held.User == c.System.Opts.User || strings.HasPrefix(held.User, sessionUser) || held.ID == own && answer.Server.Name == c.System.ConnectedServerName() {
				continue
			}
			found = append(found, listed{answer.Server.ID, held})
		}
	}
}

// Leave ends the connections of programs to the old servers for LeaveFor, and then names who came back.
func (c *Cluster) Leave(ctx context.Context) error {
	ended := 0
	for end := time.Now().Add(c.LeaveFor); time.Now().Before(end); {
		found, err := c.connections(ctx)
		if err != nil {
			return err
		}
		for _, held := range found {
			if err := c.System.Publish(fmt.Sprintf("$SYS.REQ.SERVER.%s.KICK", held.server), fmt.Appendf(nil, `{"cid":%d}`, held.ID)); err != nil {
				return err
			}
			ended++
		}
		if err := pause(ctx, c.LeaveEvery); err != nil {
			return err
		}
	}
	c.Say("ended %d connections to the old servers", ended)
	stay, err := c.connections(ctx)
	if err != nil {
		return err
	}
	users := map[string]int{}
	for _, held := range stay {
		users[held.User]++
	}
	for _, user := range slices.Sorted(maps.Keys(users)) {
		c.Say("still on the old servers: %q with %d connections", user, users[user])
	}
	return nil
}
