package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/shapetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARegistrationStoresTheCanonicalAndTheOldOwnTopic(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t)
	const target = "ses_a"
	rig.register(t, target, nil)
	row, _, err := rig.deps.registry.RefreshAt(testwait.Context(t), target)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"notifications.agent.*.ses_a", "notifications.agent.ses_a"}
	if !slices.Equal(row.Topics, want) {
		t.Fatalf("stored registration topics = %q, want %q", row.Topics, want)
	}

	t.Run("an older reader accepts the stored topics", func(t *testing.T) {
		// Every release's TopicForms is held to these shared fixtures, so an earlier reader reads
		// the stored topics as the fixtures say.
		raw, err := os.ReadFile("../../../contracts/fixtures/subject-project.json")
		if err != nil {
			t.Fatal(err)
		}
		var fixture struct {
			TopicForms []struct {
				Topic string
				Forms []string
			}
			LegacyTwin []struct{ Canonical, Twin string }
		}
		if err := json.Unmarshal(raw, &fixture); err != nil {
			t.Fatal(err)
		}
		var oldForms []string
		for _, topic := range row.Topics {
			found := false
			for _, entry := range fixture.TopicForms {
				if entry.Topic == topic {
					oldForms = append(oldForms, entry.Forms...)
					found = true
					break
				}
			}
			if !found {
				for _, entry := range fixture.LegacyTwin {
					if entry.Canonical == topic {
						oldForms = append(oldForms, topic, entry.Twin)
						found = true
						break
					}
				}
			}
			if !found {
				t.Fatalf("the base reader's fixtures contain no form for %s", topic)
			}
		}
		slices.Sort(oldForms)
		if got := slices.Compact(oldForms); !slices.Equal(got, want) {
			t.Fatalf("older reader's forms %q, want %q", got, want)
		}
	})
}

func TestARegistrationsConsumerFilterIsUnchanged(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t)
	const target = "ses_registration_filter"
	topics := []string{"notifications.team.registration", "notifications.dispatch.issue.INFRA.INFRA-12.>"}
	// The base registration added only the legacy own topic; its filter already expanded both forms.
	baseTopics := append(slices.Clone(topics), contracts.LegacyAgentSubject(target))
	base, err := json.Marshal(bus.SessionConsumerFilters(sessionConsumerFilter(target, baseTopics)))
	if err != nil {
		t.Fatal(err)
	}
	rig.register(t, target, map[string]any{"topics": topics})
	info, err := rig.consumers.Info(testwait.Context(t), target)
	if err != nil {
		t.Fatal(err)
	}
	filters := info.Config.FilterSubjects
	if info.Config.FilterSubject != "" {
		filters = []string{info.Config.FilterSubject}
	}
	current, err := json.Marshal(filters)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(current, base) {
		t.Fatalf("consumer filter bytes %s, want the base registration's %s", current, base)
	}
}

func TestPlannedHoldsTheTopicsARegistrationStores(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t)
	budgetsUntilTheDeadline(t, rig.deps)
	const target, role = "ses_shape_registration", "example-shape-role"
	rig.register(t, target, map[string]any{"topics": shapetest.Topics(role)})
	row, _, err := rig.deps.registry.RefreshAt(testwait.Context(t), target)
	if err != nil {
		t.Fatal(err)
	}
	want := shapetest.Planned(role, target)
	slices.Sort(want)
	if !slices.Equal(row.Topics, want) {
		t.Fatalf("registration stores %d topics, Planned holds %d; topic sets differ", len(row.Topics), len(want))
	}
}

func TestTheEdgeShowsBothOwnRegistrationTopics(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const target = "ses_shown_registration"
	token := rig.personToken(target, "PRIV")
	requireStatus(t, rig.subscribe(t, token, target), http.StatusOK, "register with no extra topics")
	shown := requireTopicsHidden(t, rig, token, target)
	want := contracts.TopicForms(contracts.LegacyAgentSubject(target))
	slices.Sort(shown)
	slices.Sort(want)
	if !slices.Equal(shown, want) {
		t.Fatalf("edge shown topics %q, want both own forms %q", shown, want)
	}
}
