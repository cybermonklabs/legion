package topology

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/redact"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/staticcensus"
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

type setupLayout struct {
	step         natslayout.Step
	edgeMachines []string
	users        []core.User
}

var setupLayouts = map[string]setupLayout{
	setupCompose: {step: natslayout.StepNone},
	setupAWS:     {step: natslayout.StepNone},
}

type familyTable struct {
	families []staticcensus.Family
	builders map[string]natsgrant.Permissions
}

func tableOf[F ~struct {
	Capture string
	Writers []string
}](families []F, builders map[string]natsgrant.Permissions) familyTable {
	table := familyTable{families: make([]staticcensus.Family, len(families)), builders: builders}
	for i, family := range families {
		table.families[i] = staticcensus.Family(family)
	}
	return table
}

var releasedBuilders map[string]natsgrant.Permissions

func releasedFamilies() familyTable {
	builders := releasedBuilders
	if builders == nil {
		builders = map[string]natsgrant.Permissions{}
		for _, builder := range natsgrant.Builders() {
			builders[builder.Name] = builder.Grant
		}
	}
	return tableOf(staticcensus.ReleasedFamilies(), builders)
}

func (t familyTable) deniedNames() []string {
	families := make([]natsgrant.ProtectedFamily, len(t.families))
	for i, family := range t.families {
		families[i] = natsgrant.ProtectedFamily(family)
	}
	builders := make([]natsgrant.Builder, 0, len(t.builders))
	for name, grant := range t.builders {
		builders = append(builders, natsgrant.Builder{Name: name, Grant: grant})
	}
	denied := natsgrant.DeniedFamilies(families, builders)
	slices.Sort(denied)
	return slices.Compact(denied)
}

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

type denyRead struct {
	table     familyTable
	pod       podInput
	configMap func(configMapName) configMaps

	usersRead bool
	users     staticcensus.StaticUsers
	usersErr  error
	rendered  string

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

func (d *denyRead) familyReasons(family string, users staticcensus.StaticUsers) []string {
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
			if !slices.Contains(row.Writers, name) && staticcensus.Reaches(grant.Publish, grant.PublishDeny, family) {
				reasons = append(reasons, fmt.Sprintf("the builder %s, no writer of %s, can publish on it", name, row.Capture))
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
	if d.pod.denied.ownRelease {
		return d.readRenderedUsers()
	}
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

func (d *denyRead) readRenderedUsers() (staticcensus.StaticUsers, error) {
	text, err := os.ReadFile(d.pod.authConfFile)
	if err != nil {
		return staticcensus.StaticUsers{}, fmt.Errorf("read the hub's static users: %s names a file that could not be read: %w", authConfFileEnv, redact.File(err))
	}
	users, err := staticcensus.ReadSelfContainedStaticUsers(string(text))
	if err != nil {
		// The reader's error can quote a value of the file, which can be a credential.
		return staticcensus.StaticUsers{}, errors.New("read the hub's static users: the file " + authConfFileEnv + " names is no whole hub configuration, which includes no other file and refers to no variable; the reader's error is withheld, since it can quote a credential")
	}
	if users.Empty() {
		return staticcensus.StaticUsers{}, errors.New("read the hub's static users: the file " + authConfFileEnv + " names holds no static user, so it does not show who can publish on the hub")
	}
	d.rendered = string(text)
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
	if d.pod.denied.ownRelease {
		return d.readRenderedLayout(ctx)
	}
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

func (d *denyRead) readRenderedLayout(ctx context.Context) error {
	// A text the users' reader refuses can include a file or refer to a variable, which every later
	// parse would resolve.
	if _, err := d.staticUsers(ctx); err != nil {
		return errors.New(layoutRefusal + "the hub's static users are not read, so its accounts are not judged")
	}
	setup := setupLayouts[d.pod.setup]
	inputs, err := natslayout.TopologyInputs(setup.edgeMachines)
	if err != nil {
		return fmt.Errorf("%s%w", layoutRefusal, err)
	}
	declared, err := natslayout.Declared(setup.step, inputs)
	if err != nil {
		return fmt.Errorf("%s%w", layoutRefusal, err)
	}
	difference, err := core.LayoutDifference(d.rendered, declared, setup.users)
	switch {
	case err != nil:
		return fmt.Errorf("%sread the accounts of the file %s names: %w", layoutRefusal, authConfFileEnv, err)
	case difference != "":
		return fmt.Errorf("%sthe file %s names does not hold the account layout the release declares for %s: the first difference is at %s", layoutRefusal, authConfFileEnv, d.pod.setup, difference)
	}
	return nil
}

func (v familyVerdict) String() string {
	return v.family + ": " + strings.Join(v.reasons, "; ")
}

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
