package layoutstep

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/natslayout"
)

// Read answers the hub's live step. Of the ConfigMap it judges the step alone, since a deploy must
// not fail on what a writer hold records there.
func Read(ctx context.Context, client kubernetes.Interface, namespace, statefulSetName, lastAppliedStep string) (natslayout.Step, error) {
	cm, found, err := readConfigMap(ctx, client, namespace)
	if err != nil {
		return natslayout.StepNone, err
	}
	step, err := configMapStep(cm)
	if err != nil {
		return natslayout.StepNone, err
	}
	statefulSet, err := client.AppsV1().StatefulSets(namespace).Get(ctx, statefulSetName, metav1.GetOptions{})
	absent := apierrors.IsNotFound(err)
	if err != nil && !absent {
		return natslayout.StepNone, readError("StatefulSet", err)
	}
	if cm.Data[stepKey] != "" {
		return step, nil
	}
	if !absent {
		if annotation := statefulSet.Spec.Template.Annotations[natslayout.StepAnnotation]; annotation != "" {
			return natslayout.StepNone, fmt.Errorf("StatefulSet pod template carries layout step %q but ConfigMap/%s data.step is absent or empty", annotation, configMapName)
		}
	}
	if !found && absent {
		step, err = ParseStep(lastAppliedStep)
		if err != nil {
			return natslayout.StepNone, fmt.Errorf("lastAppliedStep: %w", err)
		}
		return step, nil
	}
	return natslayout.StepNone, nil
}
