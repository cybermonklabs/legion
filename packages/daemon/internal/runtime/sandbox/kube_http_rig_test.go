package sandbox

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	k8stesting "k8s.io/client-go/testing"
)

// kubeHTTPRig exposes the rig's object trackers through actual client-go HTTP transports.
type kubeHTTPRig struct {
	g *rig
	mu sync.Mutex
	requests []string
	conflictSecret bool
}

func (h *kubeHTTPRig) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	parts := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	var group, version string
	var i int
	if len(parts) >= 3 && parts[0] == "apis" { group, version, i = parts[1], parts[2], 3
	} else if len(parts) >= 2 && parts[0] == "api" { version, i = parts[1], 2
	} else { http.Error(w, "bad API path", http.StatusNotFound); return }
	var namespace string
	if i+2 < len(parts) && parts[i] == "namespaces" { namespace, i = parts[i+1], i+2 }
	if i >= len(parts) { http.Error(w, "no resource", http.StatusNotFound); return }
	resource := parts[i]
	name := ""
	if i+1 < len(parts) { name = parts[i+1] }
	gvr := schema.GroupVersionResource{Group: group, Version: version, Resource: resource}
	kinds := map[string]string{"sandboxes":"Sandbox", "pods":"Pod", "services":"Service", "secrets":"Secret", "events":"Event", "persistentvolumeclaims":"PersistentVolumeClaim", "configmaps":"ConfigMap", "customresourcedefinitions":"CustomResourceDefinition", "deployments":"Deployment"}
	kind := kinds[resource]
	if kind == "" { http.Error(w, "unknown resource", http.StatusNotFound); return }
	var fake *k8stesting.Fake
	if resource == "sandboxes" || resource == "customresourcedefinitions" { fake = &h.g.dyn.Fake } else { fake = &h.g.kube.Fake }
	h.mu.Lock()
	h.requests = append(h.requests, req.Method+" "+req.URL.RequestURI())
	conflict := h.conflictSecret && resource == "secrets" && req.Method == http.MethodPut
	if conflict { h.conflictSecret = false }
	h.mu.Unlock()
	if conflict { h.answerError(w, apierrors.NewConflict(gvr.GroupResource(), name, fmt.Errorf("injected conflict"))); return }
	w.Header().Set("Content-Type", "application/json")
	if req.URL.Query().Get("watch") == "true" || req.URL.Query().Get("watch") == "1" {
		watcher, err := fake.InvokesWatch(k8stesting.NewWatchAction(gvr, namespace, metav1.ListOptions{}))
		if err != nil { h.answerError(w, err); return }
		defer watcher.Stop()
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok { return }
		flusher.Flush()
		encoder := json.NewEncoder(w)
		if req.URL.Query().Get("sendInitialEvents") == "true" {
			list, err := fake.Invokes(k8stesting.NewListAction(gvr, gvr.GroupVersion().WithKind(kind), namespace, metav1.ListOptions{}), nil)
			if err != nil { return }
			items, err := meta.ExtractList(list)
			if err != nil { return }
			for _, item := range items {
				item = item.DeepCopyObject()
				item.GetObjectKind().SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
				if encoder.Encode(watch.Event{Type: watch.Added, Object: item}) != nil { return }
			}
			bookmark := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": gvr.GroupVersion().String(), "kind": kind,
				"metadata": map[string]any{"resourceVersion": "1", "annotations": map[string]any{"k8s.io/initial-events-end": "true"}},
			}}
			if encoder.Encode(watch.Event{Type: watch.Bookmark, Object: bookmark}) != nil { return }
			flusher.Flush()
		}
		for {
			select {
			case <-req.Context().Done(): return
			case event, ok := <-watcher.ResultChan():
				if !ok { return }
				event.Object = event.Object.DeepCopyObject()
				event.Object.GetObjectKind().SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
				if encoder.Encode(event) != nil { return }
				flusher.Flush()
			}
		}
	}
	var action k8stesting.Action
	switch req.Method {
	case http.MethodGet:
		if name == "" { action = k8stesting.NewListAction(gvr, gvr.GroupVersion().WithKind(kind), namespace, metav1.ListOptions{})
		} else { action = k8stesting.NewGetAction(gvr, namespace, name) }
	case http.MethodPost, http.MethodPut:
		var object k8sruntime.Object
		switch resource {
		case "sandboxes": object = &unstructured.Unstructured{}
		case "pods": object = &corev1.Pod{}
		case "services": object = &corev1.Service{}
		case "secrets": object = &corev1.Secret{}
		case "events": object = &corev1.Event{}
		case "persistentvolumeclaims": object = &corev1.PersistentVolumeClaim{}
		case "configmaps": object = &corev1.ConfigMap{}
		case "deployments": object = &appsv1.Deployment{}
		case "customresourcedefinitions": object = &unstructured.Unstructured{}
		}
		if err := json.NewDecoder(req.Body).Decode(object); err != nil { http.Error(w, err.Error(), 400); return }
		if req.Method == http.MethodPost { action = k8stesting.NewCreateAction(gvr, namespace, object)
		} else { action = k8stesting.NewUpdateAction(gvr, namespace, object) }
	case http.MethodPatch:
		body, err := io.ReadAll(req.Body)
		if err != nil { http.Error(w, err.Error(), 400); return }
		action = k8stesting.NewPatchAction(gvr, namespace, name, types.PatchType(strings.Split(req.Header.Get("Content-Type"), ";")[0]), body)
	case http.MethodDelete:
		action = k8stesting.NewDeleteAction(gvr, namespace, name)
	default: http.Error(w, "unsupported method", 405); return
	}
	object, err := fake.Invokes(action, nil)
	if err != nil { h.answerError(w, err); return }
	if object == nil { object = &metav1.Status{Status: "Success"} } else {
		object = object.DeepCopyObject()
		if name == "" && req.Method == http.MethodGet {
			if list, err := meta.ListAccessor(object); err == nil { list.SetResourceVersion("1") }
		}
		objectKind := kind
		if name == "" && req.Method == http.MethodGet { objectKind += "List" }
		object.GetObjectKind().SetGroupVersionKind(gvr.GroupVersion().WithKind(objectKind))
	}
	_ = json.NewEncoder(w).Encode(object)
}

func (h *kubeHTTPRig) answerError(w http.ResponseWriter, err error) {
	status := metav1.Status{Status: "Failure", Message: err.Error(), Code: http.StatusInternalServerError}
	if e, ok := err.(apierrors.APIStatus); ok { status = e.Status() }
	status.APIVersion, status.Kind = "v1", "Status"
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(int(status.Code))
	_ = json.NewEncoder(w).Encode(status)
}
