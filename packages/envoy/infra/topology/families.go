package topology

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/staticcensus"
	"github.com/sjawhar/envoy/topology"
)

// capturedFamilies are the protected families that production's ENVOY_NOTIFICATIONS captured before
// the topology table widened it, so no run adds a capture of one.
var capturedFamilies = []string{
	bus.KeptSessionPrefix + ">",
	bus.KeptDaemonPrefix + ">",
	bus.KeptTopicPrefix + "fence.>",
	contracts.LegionWakeSubject("*"),
}

// gatedFamilies are the families production does not capture: no run adds a capture of one before
// the auth service denies the family to each client that is no writer of it. A protected family is
// one of them unless capturedFamilies names it. The mailbox streams' hold barrier lies in a family
// of its own writers, and the run judges and names it apart.
var gatedFamilies = protectedLess(capturedFamilies, bus.MailboxHoldBarrier)

func protectedLess(captured []string, apart ...string) []string {
	families := slices.Clone(apart)
	for _, family := range natsgrant.ProtectedFamilies() {
		if !slices.Contains(captured, family.Capture) {
			families = append(families, family.Capture)
		}
	}
	return families
}

type familyTable struct {
	families []staticcensus.Family
	builders []natsgrant.Builder
}

func releasedFamilies() familyTable {
	return familyTable{families: natsgrant.ProtectedFamilies(), builders: natsgrant.Builders()}
}

type familyVerdict struct {
	family  string
	reasons []string
}

const waitingReason = "waiting for the auth service: this release cannot read that it denies %s"

type denyRead struct {
	table     familyTable
	pod       podInput
	configMap func(configMapName) configMaps

	usersRead bool
	users     staticcensus.StaticUsers
	usersErr  error

	layoutRead bool
	layoutErr  error
}

func gatedBy(captures []string) []string {
	var families []string
	for _, family := range gatedFamilies {
		if slices.ContainsFunc(captures, func(capture string) bool { return topology.SubjectsOverlap(capture, family) }) {
			families = append(families, family)
		}
	}
	return families
}

func (d *denyRead) judge(ctx context.Context, captures []string) []familyVerdict {
	families := gatedBy(captures)
	verdicts := make([]familyVerdict, len(families))
	for i, family := range families {
		verdicts[i].family = family
	}
	if len(families) == 0 {
		return verdicts
	}
	var shared []string
	users, err := d.staticUsers(ctx)
	if err != nil {
		shared = append(shared, err.Error())
	}
	if err := d.layout(ctx); err != nil {
		shared = append(shared, err.Error())
	}
	for i, family := range families {
		verdicts[i].reasons = append(slices.Clone(shared), d.familyReasons(family, users)...)
	}
	return verdicts
}

func (d *denyRead) familyReasons(family string, users staticcensus.StaticUsers) []string {
	var reasons []string
	covered := false
	for _, row := range d.table.families {
		if !contracts.FilterCovers(row.Capture, family) {
			continue
		}
		covered = true
		for _, builder := range d.table.builders {
			if !slices.Contains(row.Writers, builder.Name) && !natsgrant.PassesFamily(builder.Grant, family) {
				reasons = append(reasons, fmt.Sprintf("the builder %s, no writer of %s, can publish on it", builder.Name, row.Capture))
			}
		}
		_, refused := users.Judge(row, family)
		reasons = append(reasons, refused...)
	}
	if !covered {
		reasons = append(reasons, "no row of the release's family table covers it")
	}
	return slices.Compact(reasons)
}

func (d *denyRead) staticUsers(ctx context.Context) (staticcensus.StaticUsers, error) {
	if !d.usersRead {
		d.usersRead = true
		d.users, d.usersErr = d.readStaticUsers(ctx)
	}
	return d.users, d.usersErr
}

func (d *denyRead) readStaticUsers(ctx context.Context) (staticcensus.StaticUsers, error) {
	if d.pod.authConf == nil {
		return staticcensus.StaticUsers{}, errors.New(authConfEnv + " is unset, so the hub's static users are not read")
	}
	object, err := d.configMap(*d.pod.authConf).read(ctx)
	if err != nil {
		return staticcensus.StaticUsers{}, fmt.Errorf("read the hub's static users: %w", err)
	}
	text, ok := object.data[authConfKey]
	if !ok {
		return staticcensus.StaticUsers{}, fmt.Errorf("the ConfigMap %s holds no key %s", d.pod.authConf, authConfKey)
	}
	users, err := staticcensus.ReadStaticUsers(text)
	if err != nil {
		return staticcensus.StaticUsers{}, fmt.Errorf("read the key %s of the ConfigMap %s: %w", authConfKey, d.pod.authConf, err)
	}
	return users, nil
}

const (
	authConfKey    = "auth.conf"
	denyProofs     = "envoy-deny-proofs"
	denyProofsKey  = "layout"
	layoutRefusal  = "the layout gate refuses: "
	blockUnsetText = accountsBlockEnv + " is unset, so the run enables no capture"
)

func (d *denyRead) layout(ctx context.Context) error {
	if !d.layoutRead {
		d.layoutRead = true
		d.layoutErr = d.readLayout(ctx)
	}
	return d.layoutErr
}

func (d *denyRead) readLayout(ctx context.Context) error {
	switch {
	case d.pod.accountsBlock == accountsBlockNone:
		return nil
	case d.pod.accountsBlock == "":
		return errors.New(layoutRefusal + blockUnsetText)
	case d.pod.report == nil:
		return errors.New(layoutRefusal + reportEnv + " is unset, so the run cannot read the ConfigMap " + denyProofs + " in the hub's namespace")
	}
	proofs := configMapName{namespace: d.pod.report.namespace, name: denyProofs}
	object, err := d.configMap(proofs).read(ctx)
	if err != nil {
		return fmt.Errorf("%s%w", layoutRefusal, err)
	}
	applied, ok := object.data[denyProofsKey]
	switch {
	case !ok:
		return fmt.Errorf("%sthe key %s of the ConfigMap %s is absent", layoutRefusal, denyProofsKey, proofs)
	case applied != d.pod.accountsBlock:
		return fmt.Errorf("%sthe key %s of the ConfigMap %s names the accounts block %s, not the applied %s", layoutRefusal, denyProofsKey, proofs, applied, d.pod.accountsBlock)
	}
	return nil
}

func withheldFamilies(captures []string) string {
	families := gatedBy(captures)
	if len(families) == 0 {
		return ""
	}
	return fmt.Sprintf(waitingReason, strings.Join(families, ", "))
}
