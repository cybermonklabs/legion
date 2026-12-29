package main

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/selection"
)

var codegraphWorkloadResource = schema.GroupVersionResource{Group: "kueue.x-k8s.io", Version: "v1beta2", Resource: "workloads"}

const codegraphMaxQueueWait = 10 * time.Minute
const codegraphWorkloadJobUID = "kueue.x-k8s.io/job-uid"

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
				conditions, _, err := unstructured.NestedSlice(workload.Object, "status", "conditions")
				if err != nil {
					return err
				}
				admitted := slices.ContainsFunc(conditions, func(value any) bool {
					condition, ok := value.(map[string]any)
					return ok && condition["type"] == "Admitted" && condition["status"] == "True"
				})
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
