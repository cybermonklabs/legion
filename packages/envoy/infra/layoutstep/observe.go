package layoutstep

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/validate/content"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/natslayout"
)

const configMapName = "envoy-layout-step"

const (
	stepKey       = "step"
	holdKey       = "hold"
	releasedAtKey = "releasedAt"
	gatedKey      = "gated"
)

type Observation struct {
	Exists          bool
	Step            natslayout.Step
	Hold            string
	ReleasedAt      time.Time
	Gated           []string
	ResourceVersion string
}

func ParseStep(name string) (natslayout.Step, error) {
	if name == "none" {
		return natslayout.StepNone, nil
	}
	step, err := natslayout.ParseStep(name)
	if err != nil {
		return natslayout.StepNone, errors.New("layout step must be none or a declared step")
	}
	return step, nil
}

func MatchHold(hold, holdID string) error {
	if hold != "" && hold != holdID {
		return fmt.Errorf("layout is held by %q", hold)
	}
	return nil
}

func Observe(ctx context.Context, client kubernetes.Interface, namespace string) (Observation, error) {
	cm, found, err := readConfigMap(ctx, client, namespace)
	if err != nil || !found {
		return Observation{}, err
	}
	observation := Observation{Exists: true, Hold: cm.Data[holdKey], ResourceVersion: cm.ResourceVersion}
	observation.Step, err = configMapStep(cm)
	if err != nil {
		return Observation{}, err
	}
	if released := cm.Data[releasedAtKey]; released != "" {
		if !UTCTimestamp(released) {
			return Observation{}, fmt.Errorf("ConfigMap/%s data.releasedAt must be RFC3339Nano UTC with trailing Z", configMapName)
		}
		observation.ReleasedAt, err = time.Parse(time.RFC3339Nano, released)
		if err != nil {
			return Observation{}, fmt.Errorf("ConfigMap/%s data.releasedAt must be RFC3339Nano UTC with trailing Z", configMapName)
		}
	}
	if gated := cm.Data[gatedKey]; gated != "" {
		observation.Gated = strings.Split(gated, ",")
		for index, name := range observation.Gated {
			if !statefulSetPodName(name) || index > 0 && observation.Gated[index-1] >= name {
				return Observation{}, fmt.Errorf("ConfigMap/%s data.gated must list distinct StatefulSet pod names in lexical order without whitespace", configMapName)
			}
		}
	}
	return observation, nil
}

func readConfigMap(ctx context.Context, client kubernetes.Interface, namespace string) (*corev1.ConfigMap, bool, error) {
	cm, err := client.CoreV1().ConfigMaps(namespace).Get(ctx, configMapName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return &corev1.ConfigMap{}, false, nil
	}
	if err != nil {
		return nil, false, readError("ConfigMap", err)
	}
	return cm, true, nil
}

func configMapStep(cm *corev1.ConfigMap) (natslayout.Step, error) {
	step, err := ParseStep(cm.Data[stepKey])
	if err != nil {
		return natslayout.StepNone, fmt.Errorf("ConfigMap/%s data.step: %w", configMapName, err)
	}
	return step, nil
}

// UTCTimestamp reports whether value is an RFC3339Nano time in UTC: a zero-padded date and time,
// an optional dot with one to nine fraction digits, and a trailing Z.
func UTCTimestamp(value string) bool {
	if len(value) < 20 || !strings.HasSuffix(value, "Z") {
		return false
	}
	for index := range 19 {
		switch index {
		case 4, 7:
			if value[index] != '-' {
				return false
			}
		case 10:
			if value[index] != 'T' {
				return false
			}
		case 13, 16:
			if value[index] != ':' {
				return false
			}
		default:
			if value[index] < '0' || value[index] > '9' {
				return false
			}
		}
	}
	if len(value) == 20 {
		return true
	}
	if len(value) < 22 || len(value) > 30 || value[19] != '.' {
		return false
	}
	for index := 20; index < len(value)-1; index++ {
		if value[index] < '0' || value[index] > '9' {
			return false
		}
	}
	return true
}

func statefulSetPodName(name string) bool {
	if len(content.IsDNS1123Subdomain(name)) != 0 {
		return false
	}
	separator := strings.LastIndexByte(name, '-')
	if separator <= 0 {
		return false
	}
	prefix, ordinal := name[:separator], name[separator+1:]
	if len(content.IsDNS1123Subdomain(prefix)) != 0 {
		return false
	}
	number, err := strconv.ParseUint(ordinal, 10, 32)
	return err == nil && strconv.FormatUint(number, 10) == ordinal && number <= 1<<31-1
}

func readError(resource string, err error) error {
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("layout %s read: %w", resource, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("layout %s read: %w", resource, context.DeadlineExceeded)
	}
	switch {
	case apierrors.IsForbidden(err):
		return fmt.Errorf("layout %s read forbidden", resource)
	case apierrors.IsUnauthorized(err):
		return fmt.Errorf("layout %s read unauthorized", resource)
	default:
		return fmt.Errorf("layout %s read failed", resource)
	}
}
