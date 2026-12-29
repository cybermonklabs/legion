package heldinputs

import (
	"errors"
	"slices"
	"strings"
)

// StoreTarget is a projection of the maintenance image's actual topology listing.
// Copied must be present; a backup mark is not a copied-bucket declaration.
type StoreTarget struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Copied *bool  `json:"copied"`
}

// ArgumentArrays derives operand arrays from declared rows, never a second target-name list.
// Optional store operations are admitted only when the caller lists their real implementation.
func ArgumentArrays(stack string, targets []StoreTarget, implemented []Operation, committedLanes string) ([][]string, error) {
	if !validStack(stack) {
		return nil, errors.New("invalid fixed maintenance stack")
	}
	if !validLanes(committedLanes) {
		return nil, errors.New("invalid committed lane key")
	}
	arrays := [][]string{{"streams", "update"}, {"streams", "lower"}, {"streams", "session-age"}, {"hold", "recover"}}
	if committedLanes != "" {
		arrays = append(arrays, []string{"streams", "update", "--lanes", committedLanes})
	}
	if stack == "staging" {
		arrays = append(arrays, []string{"hold", "keygen"}, []string{"hold", "restore", "--bootstrap"}, []string{"buckets", "recreate", "--bucket", "envoy_roles"})
	}
	seen := map[string]bool{}
	for _, target := range targets {
		if target.Name == "" || seen[target.Name] || target.Copied == nil || target.Kind != "stream" && target.Kind != "bucket" && target.Kind != "object" {
			return nil, errors.New("invalid or incomplete canonical topology target")
		}
		seen[target.Name] = true
		if target.Name != "ENVOY_NOTIFICATIONS" {
			arrays = append(arrays, []string{"streams", "update", "--retention-row", target.Name})
		}
		if stack != "staging" || target.Kind != "bucket" || target.Name == "KV_envoy_roles" {
			continue
		}
		if !*target.Copied && target.Name != "KV_envoy_session_marks" && target.Name != "KV_envoy_session_ends" {
			continue
		}
		bucket, ok := strings.CutPrefix(target.Name, "KV_")
		if !ok || !validConsumer(bucket) {
			return nil, errors.New("declared bucket has no canonical KV_ name")
		}
		arrays = append(arrays, []string{"buckets", "restore", "--bucket", bucket}, []string{"buckets", "restore", "--empty", "--bucket", bucket})
	}
	for _, operation := range implemented {
		switch operation {
		case StorePurgePlanted:
			arrays = append(arrays, []string{"store", "purge-planted"})
		case StoreDeleteCapture:
			arrays = append(arrays, []string{"store", "delete-capture"})
		default:
			return nil, errors.New("unknown optional maintenance operation")
		}
	}
	return arrays, nil
}

// MatchOperation admits an exact array, including the committed whole lane operand supplied by trusted settings.
func MatchOperation(stack string, args []string, targets []StoreTarget, implemented []Operation, committedLanes string) (Operation, error) {
	arrays, err := ArgumentArrays(stack, targets, implemented, committedLanes)
	if err != nil {
		return "", err
	}
	for _, allowed := range arrays {
		if !slices.Equal(args, allowed) {
			continue
		}
		if len(args) == 4 && slices.Equal(args[:3], []string{"streams", "update", "--lanes"}) {
			return StreamsUpdateLanes, nil
		}
		if slices.Equal(args, []string{"hold", "restore", "--bootstrap"}) {
			return HoldBootstrap, nil
		}
		return Operation(strings.Join(args[:2], " ")), nil
	}
	return "", errors.New("arguments are not an admitted complete maintenance command")
}
