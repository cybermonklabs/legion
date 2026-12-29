package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/selection"
)

var codegraphWorkloadResource = schema.GroupVersionResource{Group: "kueue.x-k8s.io", Version: "v1beta2", Resource: "workloads"}

const codegraphMaxQueueWait = 10 * time.Minute
const codegraphWorkloadJobUID = "kueue.x-k8s.io/job-uid"

const (
	codegraphMultiKueue            = "kueue.x-k8s.io/multikueue"
	codegraphQueueLabel            = "kueue.x-k8s.io/queue-name"
	codegraphPrebuiltWorkloadLabel = "kueue.x-k8s.io/prebuilt-workload-name"
	codegraphWorkloadAnnotation    = "kueue.x-k8s.io/workload"
	codegraphPodSetLabel           = "kueue.x-k8s.io/podset"
	codegraphLocalQueueLabel       = "kueue.x-k8s.io/local-queue-name"
	codegraphClusterQueueLabel     = "kueue.x-k8s.io/cluster-queue-name"
)

// Normalize only the manager's admission metadata, after verifying its owning Workload.
func (b *codegraphBackend) normalizeCodegraphAdmission(ctx context.Context, job *batchv1.Job) (*batchv1.Job, error) {
	name := job.Spec.Template.Annotations[codegraphWorkloadAnnotation]
	_, prebuilt := job.Labels[codegraphPrebuiltWorkloadLabel]
	if prebuilt || job.UID == "" || job.Spec.ManagedBy == nil || *job.Spec.ManagedBy != codegraphMultiKueue {
		return job, nil
	}
	if name == "" && job.Spec.Template.Labels[codegraphPodSetLabel] == "" {
		return job, nil
	}
	var workload *unstructured.Unstructured
	var err error
	if name != "" {
		workload, err = b.workloads.Get(ctx, name, metav1.GetOptions{})
	} else {
		var matches *unstructured.UnstructuredList
		matches, err = b.workloads.List(ctx, metav1.ListOptions{
			LabelSelector: labels.Set{codegraphWorkloadJobUID: string(job.UID)}.String(),
			Limit:         2,
		})
		if err == nil {
			if len(matches.Items) != 1 || matches.GetContinue() != "" {
				return nil, fmt.Errorf("Job %s has no unique Workload for UID %s", job.Name, job.UID)
			}
			workload = &matches.Items[0]
			name = workload.GetName()
		}
	}
	if err != nil {
		return nil, fmt.Errorf("read admission for Job %s: %w", job.Name, err)
	}
	owner := metav1.GetControllerOf(workload)
	if workload.GetName() != name || workload.GetNamespace() != job.Namespace || owner == nil ||
		owner.APIVersion != batchv1.SchemeGroupVersion.String() || owner.Kind != "Job" || owner.Name != job.Name || owner.UID != job.UID {
		return job, nil
	}
	localQueue, _, localErr := unstructured.NestedString(workload.Object, "spec", "queueName")
	clusterQueue, _, clusterErr := unstructured.NestedString(workload.Object, "status", "admission", "clusterQueue")
	assignments, _, assignmentsErr := unstructured.NestedSlice(workload.Object, "status", "admission", "podSetAssignments")
	if err := errors.Join(localErr, clusterErr, assignmentsErr); err != nil {
		return nil, fmt.Errorf("decode admission for Job %s: %w", job.Name, err)
	}
	if localQueue == "" || localQueue != job.Labels[codegraphQueueLabel] {
		return job, nil
	}
	admitted, err := codegraphWorkloadAdmitted(*workload)
	if err != nil {
		return nil, fmt.Errorf("decode admission status for Job %s: %w", job.Name, err)
	}
	if !admitted {
		return nil, fmt.Errorf("Job %s has admission metadata but its Workload is not admitted", job.Name)
	}
	if clusterQueue == "" || len(assignments) == 0 {
		return nil, fmt.Errorf("Job %s has admission metadata but its Workload has no current assignment", job.Name)
	}
	if len(assignments) != 1 {
		return job, nil
	}
	assignment, ok := assignments[0].(map[string]any)
	if !ok || assignment["name"] != "main" || job.Spec.Template.Labels[codegraphPodSetLabel] != "main" {
		return job, nil
	}
	metadata := map[string]string{
		codegraphPodSetLabel: "main", codegraphLocalQueueLabel: localQueue, codegraphClusterQueueLabel: clusterQueue,
	}
	for label, expected := range metadata {
		if value, exists := job.Spec.Template.Labels[label]; exists && value != expected {
			return job, nil
		}
	}
	return withoutCodegraphAdmissionMetadata(job), nil
}

func withoutCodegraphAdmissionMetadata(job *batchv1.Job) *batchv1.Job {
	normalized := job.DeepCopy()
	for _, label := range []string{codegraphPodSetLabel, codegraphLocalQueueLabel, codegraphClusterQueueLabel} {
		delete(normalized.Spec.Template.Labels, label)
	}
	delete(normalized.Spec.Template.Annotations, codegraphWorkloadAnnotation)
	return normalized
}

func codegraphWorkloadAdmitted(workload unstructured.Unstructured) (bool, error) {
	conditions, _, err := unstructured.NestedSlice(workload.Object, "status", "conditions")
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(conditions, func(value any) bool {
		condition, ok := value.(map[string]any)
		return ok && condition["type"] == "Admitted" && condition["status"] == "True"
	}), nil
}

func (b *codegraphBackend) readQueueEligibility(ctx context.Context) error {
	b.queueKnown = false
	if !b.jobsRead {
		return errors.New("manager did not answer the Job list")
	}
	waiting := maps.Clone(b.queueCandidates)
	read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
	defer cancel()
	for jobUIDs := range slices.Chunk(slices.Collect(maps.Keys(waiting)), 50) {
		requirement, err := labels.NewRequirement(codegraphWorkloadJobUID, selection.In, jobUIDs)
		if err != nil {
			return err
		}
		options := metav1.ListOptions{LabelSelector: labels.NewSelector().Add(*requirement).String(), Limit: 100}
		for {
			page, err := b.workloads.List(read, options)
			if err != nil {
				return err
			}
			for _, workload := range page.Items {
				admitted, err := codegraphWorkloadAdmitted(workload)
				if err != nil {
					return err
				}
				if admitted {
					delete(waiting, workload.GetLabels()[codegraphWorkloadJobUID])
				}
			}
			if options.Continue = page.GetContinue(); options.Continue == "" {
				break
			}
		}
	}
	b.queueLate = make(map[string]bool, len(waiting))
	for _, chain := range waiting {
		b.queueLate[chain] = true
	}
	b.queueKnown = true
	return nil
}
