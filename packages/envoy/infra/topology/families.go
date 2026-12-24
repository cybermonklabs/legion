package topology

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// gatedFamilies are the families production does not capture: no run adds a capture of one before
// the family's deny has applied and been read back, which the deny read judges.
var gatedFamilies = []string{
	"notifications.envoy.mailbox.>",
	"notifications.envoy.mailbox.hold.barrier",
	"private.*.notifications.legion.*.wake",
	"notifications.envoy.agentinput.cut",
	"notifications.envoy.context.>",
	"notifications.envoy.retire.*",
	"notifications.envoy.fanout.owner.>",
	"notifications.envoy.authority.>",
	"notifications.envoy.deadletter.*.*",
	"notifications.envoy.deadletter.r.*.*",
	"notifications.envoy.catchup.visibility",
	"notifications.envoy.catchup.witness",
	"notifications.envoy.hold.barrier",
	"notifications.envoy.brokerwake.>",
	"notifications.envoy.notice.>",
	"notifications.envoy.mark.owner.>",
	"notifications.envoy.ownerwake.>",
	"notifications.envoy.control.>",
}

type protectedFamily struct {
	Capture string
	Writers []string
}

type familyTable struct {
	families []protectedFamily
	builders map[string]natsgrant.Permissions
}

func tableOf[F ~struct {
	Capture string
	Writers []string
}](families []F, builders map[string]natsgrant.Permissions) familyTable {
	table := familyTable{families: make([]protectedFamily, len(families)), builders: builders}
	for i, family := range families {
		table.families[i] = protectedFamily(family)
	}
	return table
}

func releasedFamilies() familyTable { return tableOf[protectedFamily](nil, nil) }

type familyVerdict struct {
	family  string
	reasons []string
}

type judgment struct {
	families []familyVerdict
	waiting  bool
}

func (j judgment) refused() bool {
	return !j.waiting && slices.ContainsFunc(j.families, func(v familyVerdict) bool { return len(v.reasons) > 0 })
}

func (j judgment) names() string {
	names := make([]string, len(j.families))
	for i, verdict := range j.families {
		names[i] = verdict.family
	}
	return strings.Join(names, ", ")
}

const waitingReason = "waiting for the auth service: " + deniedEnv + " is wait, so the deny of %s is not read yet"

// denyRead judges the families a run's captures add, as the topology Job and deny-check read them:
// the release's family table and builders, the static users of the hub's auth.conf, the families
// the auth service denies, and the layout gate. It reads each ConfigMap at most once.
type denyRead struct {
	table     familyTable
	pod       podInput
	configMap func(configMapName) configMaps

	usersRead bool
	users     []staticUser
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

func (d *denyRead) judge(ctx context.Context, captures []string) judgment {
	families := gatedBy(captures)
	if len(families) == 0 {
		return judgment{}
	}
	j := judgment{families: make([]familyVerdict, len(families))}
	if len(d.table.families) == 0 || len(d.table.builders) == 0 {
		for i, family := range families {
			j.families[i] = familyVerdict{family: family, reasons: []string{"the release's family table is empty, so it judges no family's writers"}}
		}
		return j
	}
	if d.pod.denied.wait {
		for i, family := range families {
			j.families[i] = familyVerdict{family: family}
		}
		j.waiting = true
		return j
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
		j.families[i] = familyVerdict{family: family, reasons: append(slices.Clone(shared), d.familyReasons(family, users)...)}
	}
	return j
}

func (d *denyRead) familyReasons(family string, users []staticUser) []string {
	var reasons []string
	covered := false
	for _, row := range d.table.families {
		if !contracts.FilterCovers(row.Capture, family) {
			continue
		}
		covered = true
		switch {
		case !d.pod.denied.passed:
			reasons = append(reasons, deniedEnv+" is unset, so the auth service's denies are not known")
		case !slices.Contains(d.pod.denied.families, row.Capture):
			reasons = append(reasons, fmt.Sprintf("the auth service does not deny %s: %s lacks it", row.Capture, deniedEnv))
		}
		for _, name := range slices.Sorted(maps.Keys(d.table.builders)) {
			grant := d.table.builders[name]
			if !slices.Contains(row.Writers, name) && reaches(grant.Publish, grant.PublishDeny, family) {
				reasons = append(reasons, fmt.Sprintf("the builder %s, no writer of %s, can publish on it", name, row.Capture))
			}
		}
		for _, user := range users {
			if !slices.Contains(row.Writers, user.identity()) && reaches(user.allow, user.deny, family) {
				reasons = append(reasons, fmt.Sprintf("%s, no writer of %s, can publish on it", user, row.Capture))
			}
		}
	}
	if !covered {
		reasons = append(reasons, "no row of the release's family table covers it")
	}
	return slices.Compact(reasons)
}

// reaches reports whether a subject family matches lies in allow minus deny. A deny that covers
// neither the family nor the allow entry is judged as no deny, which may refuse an identity whose
// denies cover the overlap only together, never pass one that reaches the family.
func reaches(allow, deny []string, family string) bool {
	if len(allow) == 0 {
		allow = []string{">"}
	}
	for _, entry := range allow {
		if !topology.SubjectsOverlap(entry, family) {
			continue
		}
		if !slices.ContainsFunc(deny, func(d string) bool { return contracts.FilterCovers(d, family) || contracts.FilterCovers(d, entry) }) {
			return true
		}
	}
	return false
}

func (d *denyRead) staticUsers(ctx context.Context) ([]staticUser, error) {
	if !d.usersRead {
		d.usersRead = true
		d.users, d.usersErr = d.readStaticUsers(ctx)
	}
	return d.users, d.usersErr
}

func (d *denyRead) readStaticUsers(ctx context.Context) ([]staticUser, error) {
	if d.pod.authConf == nil {
		return nil, errors.New(authConfEnv + " is unset, so the hub's static users are not read")
	}
	object, err := d.configMap(*d.pod.authConf).read(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the hub's static users: %w", err)
	}
	text, ok := object.data[authConfKey]
	if !ok {
		return nil, fmt.Errorf("the ConfigMap %s holds no key %s", d.pod.authConf, authConfKey)
	}
	users, err := staticUsersOf(text)
	if err != nil {
		return nil, fmt.Errorf("read the key %s of the ConfigMap %s: %w", authConfKey, d.pod.authConf, err)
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

func (v familyVerdict) String() string {
	return v.family + ": " + strings.Join(v.reasons, "; ")
}

// admit is the topology Job's in-process read before it makes a stream (reconcile.Options.Admit).
func (d *denyRead) admit(ctx context.Context, stream string, captures []string) error {
	j := d.judge(ctx, captures)
	switch {
	case j.waiting:
		return fmt.Errorf(waitingReason+": %w", j.names(), reconcile.ErrAdmissionWaits)
	case !j.refused():
		return nil
	}
	refused := make([]string, 0, len(j.families))
	for _, verdict := range j.families {
		if len(verdict.reasons) > 0 {
			refused = append(refused, verdict.String())
		}
	}
	return fmt.Errorf("the deny read refuses the captures of %s: %s", stream, strings.Join(refused, " | "))
}
