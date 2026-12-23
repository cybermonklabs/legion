package oauthwire

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

const DeliveryFencePath = "/v1/internal/delivery/fence"

// DeliveryFenceTarget comes from a verified broker admission, not operator Pod hints.
type DeliveryFenceTarget struct {
	Issuer string `json:"issuer"`
	Namespace string `json:"namespace"`
	Name string `json:"name"`
	UID string `json:"uid"`
	Account string `json:"account"`
	Container string `json:"container"`
}

type DeliveryFenceRequest struct {
	Publisher string `json:"publisher_id"`
	Receipt *DeliveryFenceReceipt `json:"receipt,omitempty"`
}

type DeliveryFenceResponse struct {
	Target DeliveryFenceTarget `json:"target"`
	Fenced bool `json:"fenced"`
}

// DeliveryFenceReceipt describes one authenticated fencer's uninterrupted watch.
// Resource versions are opaque; event ordering is read from that watch, not from
// comparing resource-version strings. The broker trusts only the fencer account
// of the same issuer and namespace to attest the order and the authenticated GET.
type DeliveryFenceReceipt struct {
	StartVersion string `json:"start_resource_version"`
	InitialBookmark string `json:"initial_bookmark"`
	Grace int64 `json:"delete_grace_seconds"`
	DeleteHTTP int `json:"delete_http_status"`
	DeleteResponse FencePodMetadata `json:"delete_response"`
	RunningID string `json:"running_container_id"`
	Running FencePod `json:"running"`
	Terminating FencePod `json:"terminating"`
	Terminal FencePod `json:"terminal"`
	Deleted FencePod `json:"deleted"`
	NotFoundHTTP int `json:"not_found_http_status"`
}

type FencePodMetadata struct {
	Namespace string `json:"namespace"`
	Name string `json:"name"`
	UID string `json:"uid"`
	ResourceVersion string `json:"resourceVersion"`
	DeletionTimestamp *time.Time `json:"deletionTimestamp,omitempty"`
	DeletionGrace *int64 `json:"deletionGracePeriodSeconds,omitempty"`
}

func (m FencePodMetadata) IsTarget(t DeliveryFenceTarget) bool {
	return t.UID != "" && t.Namespace != "" && t.Name != "" && m.UID == t.UID && m.Namespace == t.Namespace && m.Name == t.Name && m.ResourceVersion != ""
}

func (m FencePodMetadata) Graceful() bool {
	return m.DeletionTimestamp != nil && !m.DeletionTimestamp.IsZero() && m.DeletionGrace != nil && *m.DeletionGrace > 0
}

type FenceContainer struct { Name string `json:"name"` }

type FencePod struct {
	FencePodMetadata `json:"metadata"`
	Spec struct {
		ServiceAccount string `json:"serviceAccountName"`
		Containers []FenceContainer `json:"containers"`
		Init []FenceContainer `json:"initContainers,omitempty"`
		Ephemeral []FenceContainer `json:"ephemeralContainers,omitempty"`
	} `json:"spec"`
	Status struct {
		Phase string `json:"phase"`
		Containers []FenceContainerStatus `json:"containerStatuses"`
		Init []FenceContainerStatus `json:"initContainerStatuses,omitempty"`
		Ephemeral []FenceContainerStatus `json:"ephemeralContainerStatuses,omitempty"`
	} `json:"status"`
}

type FenceContainerStatus struct {
	Name string `json:"name"`
	ID string `json:"containerID"`
	State struct {
		Running *struct{} `json:"running,omitempty"`
		Waiting *struct{} `json:"waiting,omitempty"`
		Terminated *struct{ ID string `json:"containerID"` } `json:"terminated,omitempty"`
	} `json:"state"`
}

func (p FencePod) IsTarget(t DeliveryFenceTarget) bool {
	return p.FencePodMetadata.IsTarget(t) && p.Spec.ServiceAccount != "" && t.Account == "system:serviceaccount:"+t.Namespace+":"+p.Spec.ServiceAccount
}

func (p FencePod) RunningPublisher(name string) string {
	if p.Status.Phase != "Running" || !slices.Contains(p.Spec.Containers, FenceContainer{Name:name}) { return "" }
	var found string
	for _, c := range p.Status.Containers {
		if c.Name != name { continue }
		runtime, id, ok := strings.Cut(c.ID, "://")
		if found != "" || !ok || runtime == "" || id == "" || strings.ContainsAny(c.ID, " \t\r\n") || c.State.Running == nil || c.State.Waiting != nil || c.State.Terminated != nil { return "" }
		found = c.ID
	}
	return found
}

// FullyTerminated checks the current status of every container in the actual
// spec. It never consults LastTerminationState or a process's claimed ID.
func (p FencePod) FullyTerminated(publisher, runningID string) bool {
	return runningID != "" && (p.Status.Phase == "Failed" || p.Status.Phase == "Succeeded") &&
		slices.Contains(p.Spec.Containers, FenceContainer{Name:publisher}) &&
		completeTermination(p.Spec.Containers,p.Status.Containers,publisher,runningID) &&
		completeTermination(p.Spec.Init,p.Status.Init,"","") &&
		completeTermination(p.Spec.Ephemeral,p.Status.Ephemeral,"","")
}

func completeTermination(spec []FenceContainer, statuses []FenceContainerStatus, publisher, runningID string) bool {
	if len(spec) != len(statuses) { return false }
	seen := make(map[string]bool,len(spec))
	for _, c := range statuses {
		if c.Name == "" || seen[c.Name] || !slices.Contains(spec,FenceContainer{Name:c.Name}) || c.State.Running != nil || c.State.Waiting != nil || c.State.Terminated == nil { return false }
		seen[c.Name] = true
		if c.Name == publisher && (c.ID != runningID || c.State.Terminated.ID != runningID) { return false }
	}
	return true
}

func (p FencePod) SameInventory(other FencePod) bool {
	return slices.Equal(p.Spec.Containers,other.Spec.Containers) && slices.Equal(p.Spec.Init,other.Spec.Init) && slices.Equal(p.Spec.Ephemeral,other.Spec.Ephemeral)
}

func (r DeliveryFenceReceipt) Validate(target DeliveryFenceTarget) error {
	if r.StartVersion == "" || r.InitialBookmark == "" || r.Grace <= 0 || (r.DeleteHTTP != 200 && r.DeleteHTTP != 202) || r.NotFoundHTTP != 404 ||
		!r.DeleteResponse.IsTarget(target) || !r.DeleteResponse.Graceful() || *r.DeleteResponse.DeletionGrace > r.Grace ||
		!r.Running.IsTarget(target) || r.Running.DeletionTimestamp != nil || r.Running.RunningPublisher(target.Container) != r.RunningID ||
		!r.Terminating.IsTarget(target) || !r.Terminating.Graceful() || r.Terminating.RunningPublisher(target.Container) != r.RunningID ||
		r.Terminating.ResourceVersion != r.DeleteResponse.ResourceVersion || r.Running.ResourceVersion == r.Terminating.ResourceVersion ||
		!r.Terminal.IsTarget(target) || !r.Terminal.FullyTerminated(target.Container,r.RunningID) || r.Terminal.ResourceVersion == r.Terminating.ResourceVersion ||
		!r.Deleted.IsTarget(target) || !r.Deleted.FullyTerminated(target.Container,r.RunningID) ||
		!r.Running.SameInventory(r.Terminating) || !r.Running.SameInventory(r.Terminal) || !r.Running.SameInventory(r.Deleted) {
		return fmt.Errorf("incomplete stop evidence for Pod UID %s",target.UID)
	}
	return nil
}
