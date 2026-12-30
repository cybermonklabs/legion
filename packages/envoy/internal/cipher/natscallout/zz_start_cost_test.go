//go:build unix

package natscallout

import (
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func TestZZStartCost(t *testing.T) {
	side := os.Getenv("SIDE_NAME")
	report := func(name string, count int, run func() error) {
		took := make([]time.Duration, 0, count)
		for range count {
			began := time.Now()
			if err := run(); err != nil {
				t.Fatal(name, err)
			}
			took = append(took, time.Since(began))
		}
		slices.Sort(took)
		fmt.Printf("COST %s %s %.4f %.4f\n", name, side, float64(took[count/2].Nanoseconds())/1e6, float64(took[0].Nanoseconds())/1e6)
	}
	settings := serviceSettings(t, noHub, testnats.NewCalloutKeys(t))
	report("levels-first", 1, func() error { OfferedLevels(settings); return nil })
	report("levels-again", 41, func() error { OfferedLevels(settings); return nil })
	report("layouts", 41, func() error {
		for _, step := range carriedSteps {
			if _, err := natslayout.Declared(step, natslayout.Inputs{}); err != nil {
				return err
			}
		}
		return nil
	})
	layouts, err := stepLayouts()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name  string
		kinds []config.NATSServiceKind
	}{
		{"none", nil},
		{"operator", []config.NATSServiceKind{config.NATSOperator}},
		{"operator-daemon", []config.NATSServiceKind{config.NATSOperator, config.NATSDaemon}},
		{"listener", []config.NATSServiceKind{config.NATSListener}},
		{"operator-listener", []config.NATSServiceKind{config.NATSOperator, config.NATSListener}},
		{"every-kind-of-main", []config.NATSServiceKind{config.NATSDaemon, config.NATSDispatch, config.NATSEdgeListener, config.NATSIntakeReceiver,
			config.NATSJSRead, config.NATSListener, config.NATSMeasure, config.NATSOperator, config.NATSStepDown, config.NATSTopology, config.NATSWebhookListener}},
	} {
		rig := newSizeRig(t, noHub, testnats.NewCalloutKeys(t), row.kinds...)
		report("sizes-"+row.name, 41, func() error {
			_, err := answerSizes(rig.settings, rig.deps, rig.level, rig.issuer, rig.xkey, config.GlobalNATSAccount)
			return err
		})
		if row.name != "every-kind-of-main" {
			continue
		}
		req, _, err := throwawayRequest()
		if err != nil {
			t.Fatal(err)
		}
		req.Received = time.Now()
		for _, client := range admittedClients(rig.settings, rig.deps, req.UserNkey) {
			if client.subject.phase != "" && client.subject.phase != natsgrant.OperatorPhases()[0] {
				continue
			}
			report("signin-"+client.subject.kind+client.subject.user, 41, func() error {
				decision, _, err := client.decide(layouts[natslayout.StepFirstHold])
				if err != nil {
					return err
				}
				decision.Account, decision.Labels = config.GlobalNATSAccount, client.labels
				decision.Expires = req.Received.Add(natsgrant.CalloutUserLife)
				user, refused := admit(config.GlobalNATSAccount, rig.settings.Protected, rig.level, req, decision, nil, req.Received)
				if refused != nil {
					return refused
				}
				_, err = sign(rig.issuer, req, user, nil)
				return err
			})
		}
	}
}
