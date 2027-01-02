package accountgate

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/envoy/natscensus"
)

const (
	storesContainer = "stores"
	storesFile      = "/tmp/stores.json"
	storesFlag      = "stores"
	noToken         = "no-token"
	tokenPath       = "/var/run/secrets/kubernetes.io/serviceaccount"
	storesList      = "envoy-infra topology list --json --set one --webhook-intake"
)

func (j Job) comparison(hub Hub, stores *StoresJob) *batchv1.Job {
	job := j.object(hub)
	if stores == nil {
		return job
	}
	pod := &job.Spec.Template.Spec
	compares := &pod.Containers[0]
	lists := *compares.DeepCopy()
	lists.Name, lists.Image = storesContainer, stores.Image
	lists.Command = []string{"/bin/sh", "-c", storesList + " > " + storesFile + " || true"}
	lists.VolumeMounts = append(lists.VolumeMounts, corev1.VolumeMount{Name: noToken, MountPath: tokenPath, ReadOnly: true})
	pod.Volumes = append(pod.Volumes, corev1.Volume{Name: noToken, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}})
	pod.InitContainers = []corev1.Container{lists}
	compares.Command = append(compares.Command, "--"+storesFlag, storesFile)
	return job
}

func storesAfterDeploy(file string) ([]natscensus.Store, error) {
	stores := []natscensus.Store{natscensus.NotificationStore()}
	if file == "" {
		return stores, nil
	}
	text, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("the list of the stores that this deploy makes: %w", err)
	}
	var list struct {
		Stores []struct {
			Name     string    `json:"name"`
			Subjects *[]string `json:"subjects"`
		} `json:"stores"`
	}
	if json.Unmarshal(text, &list) != nil || len(list.Stores) == 0 {
		return nil, errors.New("the image of the Job that makes the stores gave no list of them: `" + storesList + "` printed none there. Its release can be older than that command. Run it in that image to see why")
	}
	for _, store := range list.Stores {
		if store.Name == "" || store.Subjects == nil {
			return nil, errors.New("the image of the Job that makes the stores gave a list without the subjects of each store, so a reader that only this deploy's stores take would be missed. Its release is older than the field `subjects` of `" + storesList + "`: give that Job a later one")
		}
		if store.Name != stores[0].Name {
			stores = append(stores, natscensus.Store{Name: store.Name, Subjects: *store.Subjects})
		}
	}
	return stores, nil
}
