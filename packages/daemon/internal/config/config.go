package config

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/envoy/pgdsn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workspace"
	"github.com/sjawhar/legion/daemon/internal/yamlerr"
)

type Runtime struct {
	Name       string
	Kubernetes *Kubernetes
	Tmux       *Tmux
}

type ControllerLaunch string

const (
	ControllerLaunchOperator ControllerLaunch = "operator"
	ControllerLaunchDaemon   ControllerLaunch = "daemon"
)

const (
	FactScopeTree   = "tree"
	FactScopeSerial = "serial"
)

type Config struct {
	Revision         string
	SourceDigest     [sha256.Size]byte
	Project          string
	Port             int
	Bind             string
	AdvertiseHost    string
	PostgresDSN      string
	ConfigFile       string
	StateDir         string
	Runtime          Runtime
	AdmissionCap     int
	AdmissionP0Bound *int
	FactScope        string

	DaemonURL               string
	OmpInvocation           string
	OmpLaunchPrefix         []string
	ProviderKeys            []ProviderKey
	InstructionsPath        string
	instructionsUnshaped    bool
	PlanGuidancePath        string
	planGuidanceUnshaped    bool
	PrivateNameRulesFile    string
	PrivateNameRulesNamedBy string
	GitOrigin               workspace.GitOrigin
	WorkerStreamPort        int

	WorkerBootTimeout                       time.Duration
	WorkerBootRegistrationDeadlineIntervals int
	WorkerRPCTimeout                        time.Duration
	WorkerStopTimeout                       time.Duration
	TreeStopTimeout                         time.Duration
	SlowCommandTimeout                      time.Duration
	ProbeInterval                           time.Duration

	LaunchFailureLimit int
	PromptFailureLimit int
	PromptRetireLimit  int

	WorkerWakesPerMinute int
	WorkerWakeBurst      int

	GitHubGraphQLShare float64

	OperatorTokenFile          string
	StateTokenFile             string
	EnvoyURL                   string
	NatsURLs                   []string
	EnvoyTokenFile             string
	NatsNkeySeedFile           string
	NatsDaemonNkeySeedFile     string
	NatsDaemonServiceTokenFile string

	DispatchURL                 string
	DispatchTokenFile           string
	DispatchTokenBroker         bool
	DispatchTokenTransitionFile string
	Projects                    map[string]Project
	Gates                       Gates
	GitHubApps                  GitHubApps
<<<<<<< HEAD
	Linger                      time.Duration
	ProductionCheckBound        time.Duration
	PodUpdateGrace              time.Duration
	StalledTreeNotice           time.Duration
	WorkerSilence               time.Duration
	WorkerBackground            time.Duration
	PodUpdateMaxOpenRounds      *int
	PodUpdateRoundsPerMinute    *int
	ControllerWakeInterval      time.Duration
	BlockerMergeEndsWait        bool
	ControllerLaunch            ControllerLaunch
	ControllerP0                bool
	ControllerTurnBound         time.Duration
	ControllerSessionMaxAge     time.Duration
	Capabilities                Capabilities
	RoleTypes                   []plan.Type
	WorkerBackends              map[claim.Role]runtime.Backend
	Answers                     *Answers
	RoleConfigFiles             map[claim.Role][]string
	Models                      []string
	WorkerStallBackstops        map[claim.Role]time.Duration
	StallLimits                 StallLimits
	RepositoryRenames           ghrepo.Renames
	PrepushRepositories         []string
	LeakCheck                   leakguard.Setting
	ConsumerNames               consumernames.Mode
	Hooks                       []Hook
	Warnings                    []string
||||||| parent of bed01cc66cf0 (fix(legion): stop sending board wakes to the controller (INFRA-9487))
	// Linger is how long a finished tree keeps its workspace before it closes (`linger_hours`).
	Linger time.Duration
	// ProductionCheckBound is how long a merged issue's production check stays open from its
	// opening before its last look (`production_check_hours`, 14 days by default): the check's
	// bound_at is its open plus this, and the look that starts there is the last one, told that
	// the bound is up. Nothing waits on a deploy: a look is due at the moment the checking agent
	// named for itself, at the retry of a look nobody reported, or at this bound.
	ProductionCheckBound time.Duration
	// PodUpdateGrace is how long a pod's update round waits for its roles after it opens
	// (`pod_update_grace_minutes`, thirty minutes by default): an answer from every role the round
	// asks ends the round before it once no turn runs and no claim's activity report holds it
	// (internal/daemon's roundEnd.holding), and no answer, turn or background work holds the round
	// past it. It is a decimal number of minutes, as `worker_silence_minutes` is, so a live proof
	// can drive the bound inside one run.
	PodUpdateGrace time.Duration
	// StalledTreeNotice bounds the stalled-tree notice (`stalled_tree_notice_hours`, six hours by
	// default, a decimal number of hours as `production_check_hours` is): when a tree this daemon
	// runs has been quiet for longer than this and nothing of it is at work, the daemon tells the
	// project's controller once for that tree, unless the tree waits by design (admit's
	// tellStalledTrees, dispatch://INFRA-2560 R5). The quiet time and the work are what
	// `record.QuietTrees` measures — the tree's own now less the newest movement of its root, of
	// the issues under it the workflow still runs and of those issues' claims' steps — and it is
	// the one measure both the admission pass and the
	// state read, so a notice and a reported quiet time can never disagree. The pass that sends
	// the notice is the admission pass (admit's tellStalledTrees), which reads this key on every
	// pass it makes and tells the controller once for each stall: the root it names carries the
	// movement it was told for, and the tree is told again only once it moves past that mark.
	//
	// No value turns the notice off: readHours refuses zero here as it does for every key in
	// hours, and a deployment told about more trees than it wants to read raises the number, to
	// 596 hours at most. Six is the default because a tree between two turns is quiet for minutes
	// rather than hours, so a tree still quiet after six has stopped rather than paused.
	StalledTreeNotice time.Duration
	// WorkerSilence is how long a phase worker's last recorded step may be in the past before the
	// daemon reads that worker as one nothing will prompt and sends it its phase's task again
	// (`worker_silence_minutes`, thirty minutes by default): workflow.SilentPhaseWorker takes it as
	// the bound it judges a worker that is up, between turns and holding no task by. The key is a
	// number of minutes rather than of hours because the bound is tens of minutes (readMinutes),
	// and no deployment may set it under its floor (minWorkerSilence, checkWorkerSilence).
	WorkerSilence time.Duration
	// WorkerBackground is the age that triggers an architect notice for background work a session
	// has reported running in every report since it began (supervise.Claim's
	// ActivityBackgroundSince) (`worker_background_hours`, default four hours). The notice does not
	// prompt a worker. The key must exceed WorkerSilence.
	WorkerBackground time.Duration
	// PodUpdateMaxOpenRounds is how many issues may hold an open pod-update round at once
	// (`pod_update_max_open_rounds`), and PodUpdateRoundsPerMinute how many rounds one sweep may
	// open in a minute (`pod_update_rounds_per_minute`). Both are pointers because a file that
	// leaves the key out asks for no limit at all, which no number says: there is no default to
	// fall back on, and nil is how a sweep reads "open as many as the fleet needs".
	PodUpdateMaxOpenRounds   *int
	PodUpdateRoundsPerMinute *int
	// ControllerWakeInterval is the period of the daemon's `tick` controller wake
	// (`controller_wake_interval_seconds`, an hour by default); when a tick wakes the controller is
	// admission's rule (admit.Admission.wakeController and its callers). The same tick runs the
	// workflow's status repair (workflow.Engine.correctStatuses), so this period is also how long
	// an issue's Dispatch status can stand wrong before the daemon puts it back: an operator who
	// raises it to quiet the controller slows that repair by as much.
	ControllerWakeInterval time.Duration
	// ControllerLaunch is who launches the project's controller (`controller`): the operator unless
	// the file says the daemon does.
	ControllerLaunch ControllerLaunch
	// ControllerP0 is `controller_p0`: whether the daemon publishes the registered controller's
	// session to Dispatch, where it lets that session's broker credential make work of the project
	// P0 with no `p0` scope (internal/daemon's publishProjectController). Off by default, and then
	// each publication clears the binding, so Dispatch refuses the controller's P0 write as any
	// other role's. Only a daemon under DispatchTokenBroker publishes at all: under the shared token
	// the key changes nothing, which the loader warns of (resolveControllerP0).
	ControllerP0 bool
	// ControllerTurnBound is `controller_turn_bound_minutes`: how long a turn of the daemon's own
	// controller (`controller: daemon`) may stay open before its keeper ends that launch, whether
	// or not steps still arrive in the turn, and counts the end against the session
	// (internal/daemon's controllerKeeper, dispatch://INFRA-2045 R2). Ninety minutes by default,
	// above every turn of a measured week of INFRA's controller but one (defaultControllerTurnBound);
	// 0 turns the rule off.
	ControllerTurnBound time.Duration
	// ControllerSessionMaxAge is `controller_session_max_age_hours`: how old the session of the
	// daemon's own controller may grow, read from its id (a UUIDv7), before a relaunch the daemon
	// makes of it starts a fresh session in its place (supervise.Deps.ControllerSessionMaxAge,
	// dispatch://INFRA-2045 R3); the daemon stops no live controller for it. Seventy-two hours by
	// default (defaultControllerSessionMaxAge); 0 turns the rule off.
	ControllerSessionMaxAge time.Duration
	// Capabilities is the `capabilities` block; the zero value with none.
	Capabilities Capabilities
	// Roles is `roles`: the roles the deployment defines of its own, in the file's order, each
	// with its type, prompt file, model and GitHub App (Role); nil while the file defines none.
	Roles []Role
	// RoleTypes is `role_types`: the types of a step the deployment adds to Legion's five, in the
	// file's order; nil while the file names none.
	RoleTypes []plan.Type
	// WorkerBackends is `worker_backends`: the phase-worker roles that run on a backend other than
	// Oh My Pi, by role; a role it leaves out runs on Oh My Pi (BackendFor).
	WorkerBackends map[claim.Role]runtime.Backend
	// Answers is the `answers` block, settled: the model loop that answers a question to an agent
	// that is not running, from its own conversation. Nil while the loop is off: the file sets no
	// block, or sets one that names no model provider or no conversation store its runtime needs,
	// or sets one beside `dispatch_token_broker: true`, and the loader then adds the warning that
	// says why (resolveAnswers). The daemon then answers nothing, as before the block existed.
	Answers *Answers
	// RoleConfigFiles is `role_config_files`: the Oh My Pi settings overlays one role names in its
	// PI_CONFIG_FILES and no other role does, by role, each after the overlays every role names
	// (runtime.tmux.pi_config_files, or runtime.kubernetes.pod.env's PI_CONFIG_FILES); a role it
	// leaves out names those alone. Nil while the file names none.
	RoleConfigFiles map[claim.Role][]string
	// RolePromptFiles is `role_prompt_files`: replacements for built-in step role job text.
	// Paths are resolved against legion.yaml. Nil while the file names none.
	RolePromptFiles map[claim.Role]RolePromptFile
	// Models is `models`: the models the file lists, in the file's order; nil while the file names
	// none. The models a role an owner's plan defines may name are ListedModels: these, then the
	// model of each role of `roles` that they do not name.
	Models []string
	// WorkerStallBackstops is `worker_stall_backstop_hours`: how long after a role's recorded
	// last step the daemon ends the turn that step belongs to itself, by role, 0 being the
	// backstop off for that role (INFRA-1274). A role the file leaves out is not here and runs
	// on its own ladder's length (StallBackstopFor); nil while the file names none.
	WorkerStallBackstops map[claim.Role]time.Duration
	// StallLimits are the worker stall-watch numbers this daemon's own environment sets, which
	// it passes on to every session it starts. They are no legion.yaml key: the daemon holds
	// them because the floor under WorkerStallBackstops is computed from them.
	StallLimits StallLimits
	// RepositoryRenames is `repository_renames`: the repository pairs this deployment treats as
	// one repository wherever a name is compared, because a repository moved while Legion's
	// records keep the name each was written under. The zero value, which answers as
	// strings.EqualFold does, while the file configures none.
	RepositoryRenames ghrepo.Renames
	// PrepushRepositories is `prepush_repositories`: the repository URLs a push from a Legion pod
	// runs the push step for, which the Kubernetes runtime writes into every role's gh bundle
	// (ghconfig.PrepushRepositoriesFile), in file order and as written. Empty, which trusts no
	// repository, while the file names no key or writes `prepush_repositories: []`.
	PrepushRepositories []string
	// LeakCheck is `leak_check`, or leakguard.RepositoryVar and leakguard.ManifestVar in the
	// daemon's environment, which the file's members override one by one: the repository the
	// deployment's shared public leak check is read from and the check's manifest digest
	// (leakguard.Manifest). The zero Setting is a deployment that runs no shared leak check of its
	// own (resolveLeakCheck).
	LeakCheck leakguard.Setting
	// ConsumerNames is `consumer_names`: how the daemon names its durable consumers. An absent key,
	// one with no value (null) and `fixed` are the fixed names legion-go-<project>-<kind>, and
	// `fresh` a fresh physical name at each creation behind the selection record of
	// intake_consumers (intake.ConsumerSpec.Names). Any other value refuses the load, naming it, an
	// empty string included: only an absent key or one with no value is the default. The listener
	// reads its own choice from ENVOY_CONSUMER_NAMES; the daemon reads its settings from this file
	// alone, and never that variable.
	ConsumerNames consumernames.Mode
	// Hooks is `hooks`: the deployment's own prompts, each put in front of named roles every
	// Every moves back of the moves it selects. DefaultHooks() while the file names no key, and
	// empty where it writes `hooks: []`, which runs none. A `prompt_file` is resolved against
	// this file's directory and kept as a path: boot reads the words (ReadHookPrompt).
	Hooks []Hook
	// Warnings are what the loader has to say to the operator and nothing the daemon runs on, in
	// file order; empty for a file that raises none. One line names each key the file carries that
	// this daemon accepts and reads nothing from (warnedKeys, readKeys), and one each place
	// a project still sets such a key (readProject's `deploys`): the key is accepted and warned
	// about rather than refused, since the deployment that writes it releases on its own schedule
	// (docs/solutions/envoy/a-setting-another-repositorys-deployment-sets-is-removed-in-two-releases-pr2674.md).
	// After them comes the line of `controller_p0: true` beside a shared Dispatch token, where the
	// file sets it (controllerP0WithoutBroker), then at most one: the line saying the answer loop
	// is off because the file sets `answers` beside `dispatch_token_broker: true`
	// (answersOffUnderBroker), or names no model provider (answersOffWithNoProvider) or, naming
	// one, no connection to the conversation store (answersOff). Under the broker it is the broker
	// line alone; when both of the others are missing it is the provider line alone, which then
	// names both (resolveAnswers); the loader settles `answers` only once it has read every key.
	// Last comes one line for each reason a project's `default_steps` leave the task `default` with
	// a step of the type implementation that no step attests, the projects in key order
	// (checkDefaultSteps): the loader takes such steps, and a later release refuses them.
	// `legion start` logs each before any other work this boot does with the configuration, and
	// `legion config check` prints each right after its OK line, so an operator reads the
	// same sentence either way.
	Warnings []string
=======
	// Linger is how long a finished tree keeps its workspace before it closes (`linger_hours`).
	Linger time.Duration
	// ProductionCheckBound is how long a merged issue's production check stays open from its
	// opening before its last look (`production_check_hours`, 14 days by default): the check's
	// bound_at is its open plus this, and the look that starts there is the last one, told that
	// the bound is up. Nothing waits on a deploy: a look is due at the moment the checking agent
	// named for itself, at the retry of a look nobody reported, or at this bound.
	ProductionCheckBound time.Duration
	// PodUpdateGrace is how long a pod's update round waits for its roles after it opens
	// (`pod_update_grace_minutes`, thirty minutes by default): an answer from every role the round
	// asks ends the round before it once no turn runs and no claim's activity report holds it
	// (internal/daemon's roundEnd.holding), and no answer, turn or background work holds the round
	// past it. It is a decimal number of minutes, as `worker_silence_minutes` is, so a live proof
	// can drive the bound inside one run.
	PodUpdateGrace time.Duration
	// StalledTreeNotice bounds the stalled-tree notice (`stalled_tree_notice_hours`, six hours by
	// default, a decimal number of hours as `production_check_hours` is): when a tree this daemon
	// runs has been quiet for longer than this and nothing of it is at work, the daemon tells the
	// project's controller once for that tree, unless the tree waits by design (admit's
	// tellStalledTrees, dispatch://INFRA-2560 R5). The quiet time and the work are what
	// `record.QuietTrees` measures — the tree's own now less the newest movement of its root, of
	// the issues under it the workflow still runs and of those issues' claims' steps — and it is
	// the one measure both the admission pass and the
	// state read, so a notice and a reported quiet time can never disagree. The pass that sends
	// the notice is the admission pass (admit's tellStalledTrees), which reads this key on every
	// pass it makes and tells the controller once for each stall: the root it names carries the
	// movement it was told for, and the tree is told again only once it moves past that mark.
	//
	// No value turns the notice off: readHours refuses zero here as it does for every key in
	// hours, and a deployment told about more trees than it wants to read raises the number, to
	// 596 hours at most. Six is the default because a tree between two turns is quiet for minutes
	// rather than hours, so a tree still quiet after six has stopped rather than paused.
	StalledTreeNotice time.Duration
	// WorkerSilence is how long a phase worker's last recorded step may be in the past before the
	// daemon reads that worker as one nothing will prompt and sends it its phase's task again
	// (`worker_silence_minutes`, thirty minutes by default): workflow.SilentPhaseWorker takes it as
	// the bound it judges a worker that is up, between turns and holding no task by. The key is a
	// number of minutes rather than of hours because the bound is tens of minutes (readMinutes),
	// and no deployment may set it under its floor (minWorkerSilence, checkWorkerSilence).
	WorkerSilence time.Duration
	// WorkerBackground is the age that triggers an architect notice for background work a session
	// has reported running in every report since it began (supervise.Claim's
	// ActivityBackgroundSince) (`worker_background_hours`, default four hours). The notice does not
	// prompt a worker. The key must exceed WorkerSilence.
	WorkerBackground time.Duration
	// PodUpdateMaxOpenRounds is how many issues may hold an open pod-update round at once
	// (`pod_update_max_open_rounds`), and PodUpdateRoundsPerMinute how many rounds one sweep may
	// open in a minute (`pod_update_rounds_per_minute`). Both are pointers because a file that
	// leaves the key out asks for no limit at all, which no number says: there is no default to
	// fall back on, and nil is how a sweep reads "open as many as the fleet needs".
	PodUpdateMaxOpenRounds   *int
	PodUpdateRoundsPerMinute *int
	ControllerWakeInterval time.Duration
	// ControllerLaunch is who launches the project's controller (`controller`): the operator unless
	// the file says the daemon does.
	ControllerLaunch ControllerLaunch
	// ControllerP0 is `controller_p0`: whether the daemon publishes the registered controller's
	// session to Dispatch, where it lets that session's broker credential make work of the project
	// P0 with no `p0` scope (internal/daemon's publishProjectController). Off by default, and then
	// each publication clears the binding, so Dispatch refuses the controller's P0 write as any
	// other role's. Only a daemon under DispatchTokenBroker publishes at all: under the shared token
	// the key changes nothing, which the loader warns of (resolveControllerP0).
	ControllerP0 bool
	// ControllerTurnBound is `controller_turn_bound_minutes`: how long a turn of the daemon's own
	// controller (`controller: daemon`) may stay open before its keeper ends that launch, whether
	// or not steps still arrive in the turn, and counts the end against the session
	// (internal/daemon's controllerKeeper, dispatch://INFRA-2045 R2). Ninety minutes by default,
	// above every turn of a measured week of INFRA's controller but one (defaultControllerTurnBound);
	// 0 turns the rule off.
	ControllerTurnBound time.Duration
	// ControllerSessionMaxAge is `controller_session_max_age_hours`: how old the session of the
	// daemon's own controller may grow, read from its id (a UUIDv7), before a relaunch the daemon
	// makes of it starts a fresh session in its place (supervise.Deps.ControllerSessionMaxAge,
	// dispatch://INFRA-2045 R3); the daemon stops no live controller for it. Seventy-two hours by
	// default (defaultControllerSessionMaxAge); 0 turns the rule off.
	ControllerSessionMaxAge time.Duration
	// Capabilities is the `capabilities` block; the zero value with none.
	Capabilities Capabilities
	// Roles is `roles`: the roles the deployment defines of its own, in the file's order, each
	// with its type, prompt file, model and GitHub App (Role); nil while the file defines none.
	Roles []Role
	// RoleTypes is `role_types`: the types of a step the deployment adds to Legion's five, in the
	// file's order; nil while the file names none.
	RoleTypes []plan.Type
	// WorkerBackends is `worker_backends`: the phase-worker roles that run on a backend other than
	// Oh My Pi, by role; a role it leaves out runs on Oh My Pi (BackendFor).
	WorkerBackends map[claim.Role]runtime.Backend
	// Answers is the `answers` block, settled: the model loop that answers a question to an agent
	// that is not running, from its own conversation. Nil while the loop is off: the file sets no
	// block, or sets one that names no model provider or no conversation store its runtime needs,
	// or sets one beside `dispatch_token_broker: true`, and the loader then adds the warning that
	// says why (resolveAnswers). The daemon then answers nothing, as before the block existed.
	Answers *Answers
	// RoleConfigFiles is `role_config_files`: the Oh My Pi settings overlays one role names in its
	// PI_CONFIG_FILES and no other role does, by role, each after the overlays every role names
	// (runtime.tmux.pi_config_files, or runtime.kubernetes.pod.env's PI_CONFIG_FILES); a role it
	// leaves out names those alone. Nil while the file names none.
	RoleConfigFiles map[claim.Role][]string
	// RolePromptFiles is `role_prompt_files`: replacements for built-in step role job text.
	// Paths are resolved against legion.yaml. Nil while the file names none.
	RolePromptFiles map[claim.Role]RolePromptFile
	// Models is `models`: the models the file lists, in the file's order; nil while the file names
	// none. The models a role an owner's plan defines may name are ListedModels: these, then the
	// model of each role of `roles` that they do not name.
	Models []string
	// WorkerStallBackstops is `worker_stall_backstop_hours`: how long after a role's recorded
	// last step the daemon ends the turn that step belongs to itself, by role, 0 being the
	// backstop off for that role (INFRA-1274). A role the file leaves out is not here and runs
	// on its own ladder's length (StallBackstopFor); nil while the file names none.
	WorkerStallBackstops map[claim.Role]time.Duration
	// StallLimits are the worker stall-watch numbers this daemon's own environment sets, which
	// it passes on to every session it starts. They are no legion.yaml key: the daemon holds
	// them because the floor under WorkerStallBackstops is computed from them.
	StallLimits StallLimits
	// RepositoryRenames is `repository_renames`: the repository pairs this deployment treats as
	// one repository wherever a name is compared, because a repository moved while Legion's
	// records keep the name each was written under. The zero value, which answers as
	// strings.EqualFold does, while the file configures none.
	RepositoryRenames ghrepo.Renames
	// PrepushRepositories is `prepush_repositories`: the repository URLs a push from a Legion pod
	// runs the push step for, which the Kubernetes runtime writes into every role's gh bundle
	// (ghconfig.PrepushRepositoriesFile), in file order and as written. Empty, which trusts no
	// repository, while the file names no key or writes `prepush_repositories: []`.
	PrepushRepositories []string
	// LeakCheck is `leak_check`, or leakguard.RepositoryVar and leakguard.ManifestVar in the
	// daemon's environment, which the file's members override one by one: the repository the
	// deployment's shared public leak check is read from and the check's manifest digest
	// (leakguard.Manifest). The zero Setting is a deployment that runs no shared leak check of its
	// own (resolveLeakCheck).
	LeakCheck leakguard.Setting
	// ConsumerNames is `consumer_names`: how the daemon names its durable consumers. An absent key,
	// one with no value (null) and `fixed` are the fixed names legion-go-<project>-<kind>, and
	// `fresh` a fresh physical name at each creation behind the selection record of
	// intake_consumers (intake.ConsumerSpec.Names). Any other value refuses the load, naming it, an
	// empty string included: only an absent key or one with no value is the default. The listener
	// reads its own choice from ENVOY_CONSUMER_NAMES; the daemon reads its settings from this file
	// alone, and never that variable.
	ConsumerNames consumernames.Mode
	// Hooks is `hooks`: the deployment's own prompts, each put in front of named roles every
	// Every moves back of the moves it selects. DefaultHooks() while the file names no key, and
	// empty where it writes `hooks: []`, which runs none. A `prompt_file` is resolved against
	// this file's directory and kept as a path: boot reads the words (ReadHookPrompt).
	Hooks []Hook
	// Warnings are what the loader has to say to the operator and nothing the daemon runs on, in
	// file order; empty for a file that raises none. One line names each key the file carries that
	// this daemon accepts and reads nothing from (warnedKeys, readKeys), and one each place
	// a project still sets such a key (readProject's `deploys`): the key is accepted and warned
	// about rather than refused, since the deployment that writes it releases on its own schedule
	// (docs/solutions/envoy/a-setting-another-repositorys-deployment-sets-is-removed-in-two-releases-pr2674.md).
	// After them comes the line of `controller_p0: true` beside a shared Dispatch token, where the
	// file sets it (controllerP0WithoutBroker), then at most one: the line saying the answer loop
	// is off because the file sets `answers` beside `dispatch_token_broker: true`
	// (answersOffUnderBroker), or names no model provider (answersOffWithNoProvider) or, naming
	// one, no connection to the conversation store (answersOff). Under the broker it is the broker
	// line alone; when both of the others are missing it is the provider line alone, which then
	// names both (resolveAnswers); the loader settles `answers` only once it has read every key.
	// Last comes one line for each reason a project's `default_steps` leave the task `default` with
	// a step of the type implementation that no step attests, the projects in key order
	// (checkDefaultSteps): the loader takes such steps, and a later release refuses them.
	// `legion start` logs each before any other work this boot does with the configuration, and
	// `legion config check` prints each right after its OK line, so an operator reads the
	// same sentence either way.
	Warnings []string
>>>>>>> bed01cc66cf0 (fix(legion): stop sending board wakes to the controller (INFRA-9487))
}

const (
	defaultPort                 = 13370
	defaultBind                 = "127.0.0.1"
	defaultAdmissionCap         = 4
	defaultWorkerWakesPerMinute = 0
	defaultRuntimeName          = "tmux"
	defaultEnvoyURL             = "http://127.0.0.1:9020"

	DefaultGitHubGraphQLShare = 0.5
	MinGitHubGraphQLShare     = 0.01

	maxTimerSeconds = 2_147_483
	maxTimerMinutes = maxTimerSeconds / 60

	defaultWorkerSilence = 30 * time.Minute
	minWorkerSilence     = 6 * time.Minute

	defaultWorkerBackground = 4 * time.Hour

	defaultPodUpdateGrace = 30 * time.Minute

	defaultControllerTurnBound     = 90 * time.Minute
	defaultControllerSessionMaxAge = 72 * time.Hour
)

var tossedKeys = map[string]string{
	"worker_cap":                 "the running-worker cap no longer exists (LEGION-208 Requirement 8)",
	"worker_idle_retire_seconds": `an idle window retires no worker: it releases the worker's issue pod, and the key for it is runtime.kubernetes.idle_release (idle_minutes, backstop_minutes), which suspends every claim of the released pod with the source released and brings them back on the next wake (INFRA-945)`,
	"resync_interval_seconds":    `the mirror of Dispatch and GitHub as truth, and resync's drift healing, no longer exist (LEGION-208 Design, "Ported, and tossed")`,
	"max_recursion_depth":        "no agent starts a worker or an architect: the daemon starts every phase worker and every child's architect, one per issue, and the admission cap bounds how many issues run, so there is no spawn recursion to bound",
}

var warnedKeys = map[string]string{
	"max_fix_attempts":           "nothing counts fix attempts any more, no CI verdict sends work back on its own (what a settlement names is told to the roles that work the issue), and the architect decides when to stop; remove max_fix_attempts from legion.yaml (dispatch://INFRA-956 R4)",
	"review_round_cap":           "nothing counts review rounds any more, and no cap posts, notices or prompts on them: the role prompts carry what a task that keeps coming back needs, and the architect decides when to stop; remove review_round_cap from legion.yaml (INFRA-3570)",
	"pod_update_retask_hours":    "no update round asks a worker again, since the round publishes its ask once to each role's topic rather than queueing it as a task, and the round ends at its bound whatever the roles answer; remove pod_update_retask_hours from legion.yaml, where pod_update_grace_minutes is the round's one bound (dispatch://INFRA-2981 R7)",
	"pod_update_notice_hours":    "the controller is told of an update round that outlives its bound once that bound has passed, on no clock of its own; remove pod_update_notice_hours from legion.yaml, where pod_update_grace_minutes, measured from the round's opening, is that bound (dispatch://INFRA-2981 R6)",
	"github_session_rest_budget": "legion gh no longer limits or refuses an agent session's REST calls to api.github.com for their number, since Legion sets no limit on an agent's GitHub calls; its ETag cache still revalidates each eligible read; remove github_session_rest_budget from legion.yaml",
	"controller_only_exchange":   "under dispatch_token_broker, which a daemon with a dispatch_url needs to boot, every session trades for a Dispatch credential of its own, so a setting that gave one to the daemon-launched controller alone has nothing left to do; remove controller_only_exchange from legion.yaml",
	"role_prompt_files":          "Legion ignores the setting and opens no listed files. Remove role_prompt_files from legion.yaml. Put instructions in the issue's repository: .legion/roles/<role>.md, such as .legion/roles/reviewer.md. https://github.com/cybermonklabs/legion/blob/main/docs/deployment.md#roles-beyond-legions-own",
}

var migrationKeys = map[string]string{
	"dispatch_mcp_url":  "dispatch_mcp_url was replaced by dispatch_url (the service base URL, no /mcp)",
	"dispatch_project":  "dispatch_project was replaced by projects",
	"board_project_ids": "board_project_ids was replaced by projects",
	"repos":             "repos was replaced by projects",
	"app_logins":        "app_logins is not a Legion setting: human approval of a pull request is the repository's own branch protection or CODEOWNERS rule, which Legion never reads or writes",
	"worker_budget":     "worker_budget was replaced by worker_cap",
	"roles":             "roles was replaced by the roles an issue's plan defines, each a plan_role block of its plan, and by a repository's role files, .legion/roles/<role>.md, each of which adds to or replaces one of Legion's roles in that repository's work or, for a name none of Legion's, defines a role of its own: remove roles from legion.yaml",
}

const gatesMergeMessage = "gates.merge is not a Legion setting: human approval of a pull request is the repository's own branch protection or CODEOWNERS rule, which Legion never reads or writes"

type fileConfig struct {
	Project          *string
	Port             *int
	Bind             *string
	AdvertiseHost    *string
	PostgresDSN      *string
	StateDir         *string
	AdmissionCap     *int
	AdmissionP0Bound *int
	FactScope        *string
	Kubernetes       *Kubernetes
	Tmux             *Tmux
	DaemonURL        *string
	OmpInvocation    *string
	OmpLaunchPrefix  []string
	ProviderKeys     []ProviderKey
	Instructions     *string
	PlanGuidance     *string
	WorkerStreamPort *int

	BlockerMergeEndsWait *bool

	WorkerWakesPerMinute        *int
	OperatorTokenFile           *string
	StateTokenFile              *string
	PrivateNameRulesFile        *string
	EnvoyURL                    *string
	NatsURLs                    []string
	EnvoyTokenFile              *string
	NatsNkeySeedFile            *string
	GitBaseURL                  *string
	GitCAFile                   *string
	NatsDaemonNkeySeedFile      *string
	NatsDaemonServiceTokenFile  *string
	DispatchURL                 *string
	DispatchTokenFile           *string
	DispatchTokenBroker         *bool
	DispatchTokenTransitionFile *string
	Projects                    map[string]Project
	Gates                       *Gates
	GitHubApps                  *GitHubApps
	Linger                      *time.Duration
	ProductionCheckBound        *time.Duration
	PodUpdateGrace              *time.Duration
	StalledTreeNotice           *time.Duration
	WorkerSilence               *time.Duration
	WorkerBackground            *time.Duration
	ControllerTurnBound         *time.Duration
	ControllerSessionMaxAge     *time.Duration
	PodUpdateMaxOpenRounds      *int
	PodUpdateRoundsPerMinute    *int
	Controller                  *string
	ConsumerNames               *string
	ControllerP0                *bool
	Capabilities                *Capabilities
	Durations                   map[string]int
	Counts                      map[string]int
	RoleTypes                   []plan.Type
	WorkerBackends              map[claim.Role]runtime.Backend
	Answers                     *answersFile
	RoleConfigFiles             map[claim.Role][]string
	Models                      []string
	WorkerStallBackstops        map[claim.Role]time.Duration
	RepositoryRenames           []ghrepo.Rename
	LeakCheck                   *fileLeakCheck
	GitHubGraphQLShare          *float64
	Hooks                       *[]Hook
	PrepushRepositories         []string
	Warnings                    []string
}

type loadPurpose uint8

const (
	loadRuntime loadPurpose = iota
	loadValidation
	loadLookup
)

func Load(path string, env func(string) string) (Config, error) {
	return load(path, env, loadRuntime)
}

func LoadForValidation(path string, env func(string) string) (Config, error) {
	return load(path, env, loadValidation)
}

func LoadForLookup(path string, env func(string) string) (Config, error) {
	return load(path, env, loadLookup)
}

func load(path string, env func(string) string, purpose loadPurpose) (Config, error) {
	if env == nil {
		env = os.Getenv
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read %s: %w", path, err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return Config{}, fmt.Errorf("parse %s: %s", path, yamlerr.Reason(err))
	}

	root, err := rootMapping(&document)
	if err != nil {
		return Config{}, err
	}
	file, err := readKeys(root)
	if err != nil {
		return Config{}, err
	}
	cfg, err := resolve(file, env, filepath.Dir(path))
	if err != nil {
		return Config{}, err
	}
	if file.PostgresDSN != nil || cfg.GitHubApps.Implement.PrivateKey != "" || cfg.GitHubApps.Review.PrivateKey != "" {
		if cfg.ConfigFile, err = filepath.Abs(path); err != nil {
			return Config{}, fmt.Errorf("resolve the path of %s: %w", path, err)
		}
	} else {
		cfg.SourceDigest = sha256.Sum256(data)
	}
	if purpose != loadRuntime || file.GitHubApps == nil {
		return cfg, nil
	}
	apps, err := ResolveGitHubApps(cfg.GitHubApps)
	if err != nil {
		return Config{}, err
	}
	cfg.GitHubApps = apps
	return cfg, nil
}

func rootMapping(document *yaml.Node) (*yaml.Node, error) {
	if document.Kind == 0 || len(document.Content) == 0 {
		return nil, nil
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, errors.New("config file root must be a mapping")
	}
	return root, nil
}

func readKeys(root *yaml.Node) (fileConfig, error) {
	file := fileConfig{Durations: map[string]int{}, Counts: map[string]int{}}
	if root == nil {
		return file, nil
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		key, value := root.Content[i].Value, root.Content[i+1]
		var err error
		descriptor, modelled := topLevelByName[key]
		switch {
		case modelled:
			err = descriptor.Read(value, key, &file)
		case warnedKeys[key] != "":
			file.Warnings = append(file.Warnings,
				fmt.Sprintf("setting %s changes nothing: %s", key, warnedKeys[key]))
		default:
			err = classify(root.Content[i])
		}
		if err != nil {
			return fileConfig{}, err
		}
	}
	return file, nil
}

func classify(node *yaml.Node) error {
	key := node.Value
	if reason, ok := tossedKeys[key]; ok {
		return fmt.Errorf("unknown key %s: %s", key, reason)
	}
	if message, ok := migrationKeys[key]; ok {
		return errors.New(message)
	}
	if !keyShape(key) {
		return errors.New(unknownKeyAt(node, ""))
	}
	return fmt.Errorf("unknown key %s", key)
}

var keyGrammar = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

func keyShape(name string) bool {
	return keyGrammar.MatchString(name) && !redact.TokenShaped(name)
}

func tokenShaped(name string) bool {
	return redact.TokenShaped(name)
}

const keyShapeWords = "lower-case letters, digits and _, from a letter, 40 at most, with no run of 8 hex digits, no run of 10 letters and digits that holds a digit and no run of 16 letters and digits"

func unknownKeyAt(node *yaml.Node, under string) string {
	if under == "" {
		return fmt.Sprintf("unknown key at line %d, whose name has no key's shape (%s)", node.Line, keyShapeWords)
	}
	return fmt.Sprintf("unknown key at line %d under %s, whose name has no key's shape (%s)", node.Line, under, keyShapeWords)
}

func shapelessWord(place, want string) error {
	return fmt.Errorf("%s has no key's shape (%s): it must be %s", place, keyShapeWords, want)
}

func lineOf(field string, node *yaml.Node) string {
	return fmt.Sprintf("%s at line %d", field, node.Line)
}

func wordNamed(field, word string) string {
	if keyShape(word) {
		return field + " " + strconv.Quote(word)
	}
	return field
}

func entryNamed(field string, index int, word string) string {
	if keyShape(word) {
		return fmt.Sprintf("%s entry %q", field, word)
	}
	return fmt.Sprintf("%s entry %d", field, index+1)
}

var pathWord = regexp.MustCompile(`^[a-z0-9._/-]+$`)

func pathShape(path string) bool {
	return pathWord.MatchString(path) && !tokenShaped(path)
}

func nameShape(name string) bool {
	return keyShape(name) || roleWordShape(name)
}

func memberField(key, name, place string) string {
	if place != "" {
		return key + place
	}
	return key + "." + name
}

func readRuntime(value *yaml.Node) (*Kubernetes, *Tmux, error) {
	if value.Tag == "!!null" {
		return nil, nil, nil
	}
	if value.Kind == yaml.ScalarNode {
		switch value.Value {
		case "tmux":
			return nil, nil, nil
		case "kubernetes":
			return nil, nil, errors.New("runtime.kubernetes is required when runtime is kubernetes")
		}
		return nil, nil, errors.New("runtime must be 'tmux' or 'kubernetes'")
	}
	shape := errors.New("runtime accepts tmux, kubernetes, or a mapping with the single key kubernetes or tmux")
	if value.Kind != yaml.MappingNode || len(value.Content) != 2 {
		return nil, nil, shape
	}
	switch value.Content[0].Value {
	case "kubernetes":
		k, err := readKubernetes(value.Content[1])
		return k, nil, err
	case "tmux":
		t, err := readTmux(value.Content[1])
		return nil, t, err
	}
	return nil, nil, shape
}

func readString(value *yaml.Node, key string) (*string, error) {
	if value == nil || value.Tag == "!!null" {
		return nil, nil
	}
	var read string
	if value.Kind != yaml.ScalarNode || value.Decode(&read) != nil {
		return nil, fmt.Errorf("%s must be a string", key)
	}
	return &read, nil
}

func readBool(value *yaml.Node, key string) (*bool, error) {
	if value == nil || value.Tag == "!!null" {
		return nil, nil
	}
	var read bool
	if value.Tag != "!!bool" || value.Decode(&read) != nil {
		return nil, fmt.Errorf("%s must be true or false", key)
	}
	return &read, nil
}

func readNonEmptyString(value *yaml.Node, key string) (*string, error) {
	read, err := readString(value, key)
	if err != nil || read == nil {
		return read, err
	}
	if strings.TrimSpace(*read) == "" {
		return nil, fmt.Errorf("%s must not be empty", key)
	}
	return read, nil
}

func stringOf(value *yaml.Node, key string) (string, error) {
	read, err := readString(value, key)
	if err != nil || read == nil {
		return "", err
	}
	return *read, nil
}

func cleanAbsolutePath(value *yaml.Node, key string) (string, error) {
	path, err := stringOf(value, key)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", fmt.Errorf("%s must be a clean absolute path: the daemon reads it at boot from wherever it starts", key)
	}
	return path, nil
}

func optionalString(value *yaml.Node, key string) (string, error) {
	read, err := readNonEmptyString(value, key)
	if err != nil || read == nil {
		return "", err
	}
	return *read, nil
}

func requiredString(value *yaml.Node, key, why string) (string, error) {
	read, err := optionalString(value, key)
	if err == nil && read == "" {
		err = errors.New(key + " is required" + why)
	}
	return read, err
}

type unknownKeyError struct {
	key  string
	node *yaml.Node
}

func (e unknownKeyError) Error() string {
	if !keyShape(e.node.Value) {
		return unknownKeyAt(e.node, e.key)
	}
	return fmt.Sprintf("unknown key %s.%s", e.key, e.node.Value)
}

func describedMembers(value *yaml.Node, key, group string) (map[string]*yaml.Node, error) {
	described, ok := nestedByPath[group]
	if !ok {
		panic("config: no nestedKeys group " + group)
	}
	found := map[string]*yaml.Node{}
	seen := map[string]bool{}
	for i := 0; i+1 < len(value.Content); i += 2 {
		name, node := value.Content[i].Value, value.Content[i+1]
		if !slices.ContainsFunc(described.Members, func(m member) bool { return m.Name == name }) {
			return nil, unknownKeyError{key, value.Content[i]}
		}
		if seen[name] {
			return nil, fmt.Errorf("%s names %s twice", key, name)
		}
		seen[name] = true
		if node.Tag != "!!null" {
			found[name] = node
		}
	}
	return found, nil
}

func namesKey(value *yaml.Node, name string) bool {
	for i := 0; i+1 < len(value.Content); i += 2 {
		if value.Content[i].Value == name {
			return true
		}
	}
	return false
}

func readNatsURLs(value *yaml.Node, key string) ([]string, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s must be an array of non-empty strings", key)
	}
	flow := value.Style&yaml.FlowStyle != 0
	read := make([]string, 0, len(value.Content))
	urls := make([]string, 0, len(value.Content))
	for index, item := range value.Content {
		var raw string
		if item.Kind != yaml.ScalarNode || item.Tag != "!!str" || item.Decode(&raw) != nil || raw == "" {
			return nil, fmt.Errorf("%s entry %d must be a non-empty string", key, index+1)
		}
		if flow && item.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle) == 0 && strings.Contains(raw, "@") {
			return nil, fmt.Errorf("%s entry %d carries a user name or password in an unquoted [...] list item; quote it, or write the list as a block list", key, index+1)
		}
		if strings.Contains(raw, ",") {
			return nil, fmt.Errorf("%s entry %d cannot be read: %s", key, index+1, natsurl.CommaReason)
		}
		parsed, err := endpointURL(raw, key)
		if err != nil {
			return nil, fmt.Errorf("%s entry %d%s", key, index+1, strings.TrimPrefix(err.Error(), key))
		}
		if why := natsurl.EntryRefusal(raw); why != "" {
			return nil, fmt.Errorf("%s entry %d cannot be read: %s", key, index+1, why)
		}
		if !dialableAuthority(parsed) {
			return nil, fmt.Errorf("%s entry %d cannot be read: its host and port are no address the NATS client can dial; write an IPv6 host in brackets ([::1]:4222), and a port from 1 to 65535 or none", key, index+1)
		}
		read = append(read, raw)
		if !slices.Contains(urls, raw) {
			urls = append(urls, raw)
		}
	}
	for index := 1; index < len(read); index++ {
		if websocketURL(read[index]) != websocketURL(read[0]) {
			return nil, fmt.Errorf("%s entry %d cannot be read: the list mixes websocket (ws, wss) and other (nats, tls) schemes, which the NATS client refuses; list servers of one kind", key, index+1)
		}
	}
	if _, position, why := natsurl.Check(read); why != "" {
		return nil, fmt.Errorf("%s entry %d cannot be read: %s", key, position, why)
	}
	return urls, nil
}

func dialableAuthority(parsed *url.URL) bool {
	authority, port := strings.TrimSuffix(parsed.Host, ":"), parsed.Port()
	if port == "" {
		authority += ":4222"
	}
	if _, _, err := net.SplitHostPort(authority); err != nil {
		return false
	}
	if port == "" {
		return true
	}
	number, err := strconv.Atoi(port)
	return err == nil && number >= 1 && number <= 65535
}

func websocketURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && (strings.EqualFold(parsed.Scheme, "ws") || strings.EqualFold(parsed.Scheme, "wss"))
}

func dispatchBase(value, key string) (string, error) {
	base, err := httpBase(value, key)
	if err != nil {
		return "", err
	}
	if strings.HasSuffix(base, "/mcp") {
		return "", fmt.Errorf("%s must be the dispatch service base URL, not the /mcp endpoint", key)
	}
	return base, nil
}

func httpBase(value, key string) (string, error) {
	parsed, err := validURL(value, key)
	if err != nil {
		return "", err
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		if !keyShape(parsed.Scheme) {
			return "", shapelessWord(key+"'s scheme", "http or https")
		}
		return "", fmt.Errorf("%s must be http or https, not %q", key, parsed.Scheme)
	}
	return trimmedBase(parsed, key)
}

func readStrings(value *yaml.Node, key string) ([]string, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	refusal := fmt.Errorf("%s must be an array of non-empty strings", key)
	if value.Kind != yaml.SequenceNode {
		return nil, refusal
	}
	read := make([]string, 0, len(value.Content))
	for _, entry := range value.Content {
		var s string
		if entry.Kind != yaml.ScalarNode || entry.Tag != "!!str" || entry.Decode(&s) != nil || s == "" {
			return nil, refusal
		}
		read = append(read, s)
	}
	return read, nil
}

func readLaunchPrefix(value *yaml.Node, key string) ([]string, error) {
	prefix, err := readStrings(value, key)
	if err != nil || len(prefix) == 0 {
		return prefix, err
	}
	if filepath.Base(prefix[0]) == "secrets" {
		return nil, errors.New(`omp_launch_prefix runs "secrets", which cannot decrypt inside a Go pane (it runs with no terminal and no session token); name the keys in provider_keys instead`)
	}
	return prefix, nil
}

var envVarName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

const envNameRule = "must be an environment variable name (letters, digits, and underscores, not starting with a digit)"

func envNameRefusal(key string, entry int) error {
	return fmt.Errorf("%s entry %d: its key %s", key, entry, envNameRule)
}

var providerVarName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

const providerVarRule = "must be an upper-case environment variable name (upper-case letters, digits, and underscores, not starting with a digit)"

func providerVarNamed(env string, entry int) string {
	if tokenShaped(env) {
		return fmt.Sprintf("the variable of entry %d", entry)
	}
	return env
}

const spendAttributesRule = "a value the agent's OpenTelemetry detector would throw on, which costs the launch every attribute of the variable, the operator's own among them"

func spendAttributesRefusal(value string) string {
	for index, member := range strings.Split(value, ",") {
		why := runtime.SpendAttributesRefusal(member)
		if why == "" {
			continue
		}
		rest := strings.TrimPrefix(why, "its member ")
		quoted, err := strconv.QuotedPrefix(rest)
		if err != nil {
			return fmt.Sprintf("its member %d is one the detector throws on", index+1)
		}
		return fmt.Sprintf("its member %d%s", index+1, strings.TrimPrefix(rest, quoted))
	}
	return ""
}

type ProviderKey struct {
	Env    string
	Secret string
	File   string
}

const providerKeyFilePrefix = "file:"

const providerKeysShape = "provider_keys must be a mapping of the variable OMP reads to the key that holds it (a secretsd key, or file:/abs/path under runtime tmux; under runtime kubernetes, a key of the providers Secret), e.g. {GEMINI_API_KEY: GEMINI_API_KEY_TESTS}"

var PaneGitHubNames = []string{"GH_CONFIG_DIR", "GH_TOKEN", "GITHUB_TOKEN", "GH_HOST", "LEGION_GH_OWNERS_DIR", "LEGION_GH_PATH"}

func readProviderKeys(value *yaml.Node, key string) ([]ProviderKey, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, errors.New(providerKeysShape)
	}
	keys := []ProviderKey{}
	seen := map[string]int{}
	for i := 0; i+1 < len(value.Content); i += 2 {
		envNode, secretNode := value.Content[i], value.Content[i+1]
		env, entry := envNode.Value, i/2+1
		if envNode.Kind != yaml.ScalarNode || !providerVarName.MatchString(env) {
			return nil, fmt.Errorf("%s entry %d: its key (the variable OMP reads) %s", key, entry, providerVarRule)
		}
		named := providerVarNamed(env, entry)
		if strings.HasPrefix(env, "AGENT_SECRETS_") {
			return nil, fmt.Errorf("%s names %s: an AGENT_SECRETS_* variable is the runtime's (AGENT_SECRETS_URL, AGENT_SECRETS_KEY_DIR) or the daemon's own agent-secrets machine login, and is never exported into an agent's environment", key, named)
		}
		if slices.Contains(PaneGitHubNames, env) {
			return nil, fmt.Errorf("%s names %s, which the daemon sets on every pane and pod (the role's GitHub App tokens are the gh files under LEGION_GH_OWNERS_DIR, GH_CONFIG_DIR its issue's owner's and LEGION_GH_PATH the real gh `legion gh` runs; GH_TOKEN, GITHUB_TOKEN and GH_HOST are emptied so nothing outranks them), so a provider key may not use that name", key, env)
		}
		if earlier, twice := seen[env]; twice {
			if tokenShaped(env) {
				return nil, fmt.Errorf("%s entry %d names the variable entry %d names: a variable is named once", key, entry, earlier)
			}
			return nil, fmt.Errorf("%s names %s twice", key, env)
		}
		seen[env] = entry
		var secret string
		if secretNode.Kind != yaml.ScalarNode || secretNode.Decode(&secret) != nil {
			return nil, fmt.Errorf("%s value for %s (the key that holds it) must be a string", key, named)
		}
		if path, isFile := strings.CutPrefix(secret, providerKeyFilePrefix); isFile {
			if !filepath.IsAbs(path) {
				return nil, fmt.Errorf("%s value for %s names a file by a path that is not absolute; write %s/abs/path", key, named, providerKeyFilePrefix)
			}
			keys = append(keys, ProviderKey{Env: env, File: filepath.Clean(path)})
			continue
		}
		if !envVarName.MatchString(secret) {
			return nil, fmt.Errorf("%s value for %s (the key that holds it) %s, or %s and an absolute path", key, named, envNameRule, providerKeyFilePrefix)
		}
		keys = append(keys, ProviderKey{Env: env, Secret: secret})
	}
	return keys, nil
}

func readInt(value *yaml.Node, key string) (*int, error) {
	if value == nil || value.Tag == "!!null" {
		return nil, nil
	}
	var read int
	if value.Tag != "!!int" || value.Decode(&read) != nil {
		return nil, fmt.Errorf("%s must be an integer", key)
	}
	return &read, nil
}

func readHours(value *yaml.Node, key string) (*time.Duration, error) {
	return readUnit(value, key, time.Hour, maxTimerSeconds/3600)
}

func readMinutes(value *yaml.Node, key string) (*time.Duration, error) {
	return readUnit(value, key, time.Minute, maxTimerMinutes)
}

func readUnit(value *yaml.Node, key string, unit time.Duration, most int) (*time.Duration, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	var read float64
	if (value.Tag != "!!int" && value.Tag != "!!float") || value.Decode(&read) != nil {
		return nil, fmt.Errorf("%s must be a number", key)
	}
	if !(read > 0) {
		return nil, fmt.Errorf("%s must be a positive number", key)
	}
	if read > float64(most) {
		return nil, fmt.Errorf("%s must be at most %d", key, most)
	}
	duration := time.Duration(math.Round(read * float64(unit)))
	if duration <= 0 {
		return nil, fmt.Errorf("%s must be a positive number", key)
	}
	return &duration, nil
}

func readMinutesOrOff(value *yaml.Node, key string) (*time.Duration, error) {
	return readUnitOrOff(value, key, time.Minute, maxTimerMinutes)
}

func readHoursOrOff(value *yaml.Node, key string) (*time.Duration, error) {
	return readUnitOrOff(value, key, time.Hour, maxTimerSeconds/3600)
}

func readUnitOrOff(value *yaml.Node, key string, unit time.Duration, most int) (*time.Duration, error) {
	var read float64
	if (value.Tag == "!!int" || value.Tag == "!!float") && value.Decode(&read) == nil && read == 0 {
		off := time.Duration(0)
		return &off, nil
	}
	duration, err := readUnit(value, key, unit, most)
	if err != nil {
		return nil, fmt.Errorf("%w, or 0 to turn the rule off", err)
	}
	return duration, nil
}

func readShare(value *yaml.Node, key string) (*float64, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	var read float64
	if (value.Tag != "!!int" && value.Tag != "!!float") || value.Decode(&read) != nil {
		return nil, fmt.Errorf("%s must be a number", key)
	}
	if math.IsNaN(read) || math.IsInf(read, 0) || read < MinGitHubGraphQLShare || read > 1 {
		return nil, fmt.Errorf("%s must be at least %v and at most 1", key, MinGitHubGraphQLShare)
	}
	return &read, nil
}

func validURL(value, key string) (*url.URL, error) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("%s must be a valid URL", key)
	}
	if natsurl.UserinfoPastHost(parsed) {
		return nil, fmt.Errorf("%s cannot be read: %s", key, natsurl.UserinfoPastHostReason)
	}
	return parsed, nil
}

func endpointURL(value, key string) (*url.URL, error) {
	parsed, err := validURL(value, key)
	if err != nil {
		return nil, err
	}
	if err := noQueryOrFragment(parsed, key); err != nil {
		return nil, fmt.Errorf("%w; use URL userinfo or a secret for credentials", err)
	}
	return parsed, nil
}

func noQueryOrFragment(parsed *url.URL, key string) error {
	if parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return fmt.Errorf("%s must not include a query string or fragment", key)
	}
	return nil
}

func baseURL(value, key string) (string, error) {
	parsed, err := validURL(value, key)
	if err != nil {
		return "", err
	}
	return trimmedBase(parsed, key)
}

func trimmedBase(parsed *url.URL, key string) (string, error) {
	if err := noQueryOrFragment(parsed, key); err != nil {
		return "", err
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

func underConfig(path, configDir string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(configDir, path)
}

func resolve(file fileConfig, env func(string) string, configDir string) (Config, error) {
	cfg := Config{
		Port:                    defaultPort,
		Bind:                    defaultBind,
		Runtime:                 Runtime{Name: defaultRuntimeName},
		AdmissionCap:            defaultAdmissionCap,
		WorkerWakesPerMinute:    defaultWorkerWakesPerMinute,
		GitHubGraphQLShare:      DefaultGitHubGraphQLShare,
		EnvoyURL:                defaultEnvoyURL,
		Gates:                   Gates{Design: DesignGateRootIssues.Steps()},
		Linger:                  72 * time.Hour,
		ProductionCheckBound:    336 * time.Hour,
		PodUpdateGrace:          defaultPodUpdateGrace,
		StalledTreeNotice:       6 * time.Hour,
		WorkerSilence:           defaultWorkerSilence,
		WorkerBackground:        defaultWorkerBackground,
		ControllerTurnBound:     defaultControllerTurnBound,
		ControllerSessionMaxAge: defaultControllerSessionMaxAge,
		Warnings:                file.Warnings,
	}
	if file.Project == nil || strings.TrimSpace(*file.Project) == "" {
		return Config{}, errors.New("project is required")
	}
	if err := CheckProjectKey(*file.Project); err != nil {
		return Config{}, err
	}
	cfg.Project = *file.Project

	if file.StateDir == nil || strings.TrimSpace(*file.StateDir) == "" {
		return Config{}, errors.New("state_dir is required")
	}
	absolute, err := filepath.Abs(underConfig(*file.StateDir, configDir))
	if err != nil {
		return Config{}, fmt.Errorf("resolve state_dir: %w", err)
	}
	if strings.ContainsAny(absolute, "\n\r") {
		return Config{}, errors.New("state_dir, as the daemon resolves it, holds a line break, which a state directory may not hold: under tmux the working copy line every phase task opens with names a workspace directory under it and ends at its line break")
	}
	if root := workspace.WorkspaceRoot(absolute); root == workspace.VirtualRoot || strings.HasPrefix(root, workspace.VirtualRoot+string(filepath.Separator)) {
		return Config{}, fmt.Errorf("state_dir %s lays its workspaces out at %s, under %s, where every workspace is read as a virtual-mode pod's", absolute, root, workspace.VirtualRoot)
	}
	cfg.StateDir = absolute

	cfg.PostgresDSN = env("LEGION_POSTGRES_DSN")
	postgresKey := "LEGION_POSTGRES_DSN"
	if file.PostgresDSN != nil {
		cfg.PostgresDSN, postgresKey = *file.PostgresDSN, "postgres_dsn"
	}
	if strings.TrimSpace(cfg.PostgresDSN) == "" {
		return Config{}, errors.New("postgres_dsn is required (or set LEGION_POSTGRES_DSN)")
	}
	if err := pgdsn.Refusal(postgresKey, cfg.PostgresDSN); err != nil {
		return Config{}, err
	}

	if named := env(leakguard.RulesFileVar); named != "" {
		cfg.PrivateNameRulesFile, cfg.PrivateNameRulesNamedBy = named, leakguard.RulesFileVar
	}
	if file.PrivateNameRulesFile != nil {
		cfg.PrivateNameRulesFile, cfg.PrivateNameRulesNamedBy = underConfig(*file.PrivateNameRulesFile, configDir), "private_name_rules_file"
	}
	if err := resolveGitOrigin(file, configDir, &cfg); err != nil {
		return Config{}, err
	}

	if file.Port != nil {
		cfg.Port = *file.Port
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return Config{}, errors.New("port must be a valid TCP port (1-65535)")
	}

	if file.Bind != nil {
		cfg.Bind = *file.Bind
	}
	if strings.TrimSpace(cfg.Bind) == "" {
		return Config{}, errors.New("bind must not be empty")
	}
	if file.AdvertiseHost != nil {
		if file.Kubernetes == nil {
			return Config{}, errors.New("advertise_host is not used when runtime is tmux: every pane dials the daemon's own unix socket; remove advertise_host")
		}
		cfg.AdvertiseHost = *file.AdvertiseHost
	}
	if err := resolveDispatchTokenBroker(file, configDir, &cfg); err != nil {
		return Config{}, err
	}

	if file.Kubernetes != nil {
		if err := resolveKubernetes(file, configDir, &cfg); err != nil {
			return Config{}, err
		}
	}
	if cfg.Runtime.Tmux, err = resolveTmux(file.Tmux, configDir); err != nil {
		return Config{}, err
	}
	if err := checkProviderKeyFiles(file); err != nil {
		return Config{}, err
	}
	if err := checkTmuxProviderKeyNames(file); err != nil {
		return Config{}, err
	}

	switch {
	case file.AdmissionCap != nil:
		cfg.AdmissionCap = *file.AdmissionCap
	case env("LEGION_ADMISSION_CAP") != "":
		parsed, err := strconv.Atoi(env("LEGION_ADMISSION_CAP"))
		if err != nil || parsed < 1 {
			return Config{}, errors.New("LEGION_ADMISSION_CAP must be a positive integer")
		}
		cfg.AdmissionCap = parsed
	}
	if cfg.AdmissionCap < 1 {
		return Config{}, errors.New("admission_cap must be a positive integer")
	}
	if file.AdmissionP0Bound != nil {
		if !store.ValidP0Bound(*file.AdmissionP0Bound) {
			return Config{}, fmt.Errorf("admission_p0_bound must be %s, or left out for no bound", store.P0BoundRange)
		}
		cfg.AdmissionP0Bound = new(*file.AdmissionP0Bound)
	}
	cfg.FactScope = FactScopeTree
	if file.FactScope != nil {
		if *file.FactScope != FactScopeTree && *file.FactScope != FactScopeSerial {
			return Config{}, fmt.Errorf("fact_scope must be %s or %s (got %q)", FactScopeTree, FactScopeSerial, *file.FactScope)
		}
		cfg.FactScope = *file.FactScope
	}

	if file.WorkerWakesPerMinute != nil {
		cfg.WorkerWakesPerMinute = *file.WorkerWakesPerMinute
	}
	if cfg.WorkerWakesPerMinute < 0 {
		return Config{}, errors.New("worker_wakes_per_minute must be 0 (the pacing off) or a positive integer")
	}
	if file.ControllerTurnBound != nil {
		cfg.ControllerTurnBound = *file.ControllerTurnBound
	}
	if file.ControllerSessionMaxAge != nil {
		cfg.ControllerSessionMaxAge = *file.ControllerSessionMaxAge
	}

	if file.GitHubGraphQLShare != nil {
		cfg.GitHubGraphQLShare = *file.GitHubGraphQLShare
	}

	if err := resolveStage2(file, configDir, &cfg); err != nil {
		return Config{}, err
	}
	if err := resolveStage3(file, configDir, &cfg); err != nil {
		return Config{}, err
	}
	cfg.RoleTypes = file.RoleTypes
	if err := resolveControllerLaunch(file, &cfg); err != nil {
		return Config{}, err
	}
	resolveControllerP0(file, &cfg)
	cfg.BlockerMergeEndsWait = file.BlockerMergeEndsWait != nil && *file.BlockerMergeEndsWait
	if err := checkSlackChannels(cfg); err != nil {
		return Config{}, err
	}
	if file.Capabilities != nil {
		cfg.Capabilities = *file.Capabilities
	}
	cfg.WorkerBackends = file.WorkerBackends
	cfg.RoleConfigFiles, cfg.Models = file.RoleConfigFiles, file.Models
	if err := checkRoleConfigFiles(cfg); err != nil {
		return Config{}, err
	}
	cfg.WorkerStallBackstops, cfg.StallLimits = file.WorkerStallBackstops, resolveStallLimits(env)
	if err := checkStallBackstops(cfg); err != nil {
		return Config{}, err
	}
	if err := checkWorkerSilence(cfg); err != nil {
		return Config{}, err
	}
	if err := checkWorkerBackground(cfg); err != nil {
		return Config{}, err
	}
	if err := checkMemory(cfg); err != nil {
		return Config{}, err
	}
	if err := checkExperiments(cfg); err != nil {
		return Config{}, err
	}
	if err := checkRepositoryRenames(file, &cfg); err != nil {
		return Config{}, err
	}
	cfg.PrepushRepositories = file.PrepushRepositories
	if err := resolveLeakCheck(file, env, &cfg); err != nil {
		return Config{}, err
	}
	if err := resolveConsumerNames(file, &cfg); err != nil {
		return Config{}, err
	}
	if err := checkCommitIssueTrailerRenames(&cfg); err != nil {
		return Config{}, err
	}
	if err := resolveAnswers(file, configDir, &cfg); err != nil {
		return Config{}, err
	}
	cfg.Hooks = settleHooks(file.Hooks, configDir)
	warnings, err := checkDeploymentRoleKeys(cfg)
	if err != nil {
		return Config{}, err
	}
	cfg.Warnings = append(cfg.Warnings, warnings...)
	if cfg.Runtime.Name == "kubernetes" {
		if err := checkPodReachable(cfg); err != nil {
			return Config{}, err
		}
		if cfg.WorkerStopTimeout < shim.MinStopGrace {
			return Config{}, fmt.Errorf("worker_stop_timeout_seconds must be at least %d when runtime is kubernetes: a role's stop gives its agent %s to exit, drains its output for %s and waits %s for the CodeGraph warm-up to release its lease (%s + %s + %s = %s)",
				int(shim.MinStopGrace/time.Second), shim.DefaultGrace, shim.DrainTimeout, shim.MinWarmUpDrain,
				shim.DefaultGrace, shim.DrainTimeout, shim.MinWarmUpDrain, shim.MinStopGrace)
		}
	}
	return cfg, nil
}

func resolveControllerLaunch(file fileConfig, cfg *Config) error {
	cfg.ControllerLaunch = ControllerLaunchOperator
	if file.Controller != nil {
		switch launch := ControllerLaunch(*file.Controller); launch {
		case ControllerLaunchOperator:
		case ControllerLaunchDaemon:
			if cfg.DispatchURL == "" {
				return errors.New("controller: daemon needs dispatch_url: the controller the daemon launches works the project's Dispatch issues")
			}
			cfg.ControllerLaunch = launch
		default:
			if !keyShape(*file.Controller) {
				return shapelessWord("controller", "'operator' or 'daemon'")
			}
			return fmt.Errorf("controller must be 'operator' or 'daemon' (got %q)", *file.Controller)
		}
	}
	if k := file.Kubernetes; k != nil && cfg.ControllerLaunch != ControllerLaunchDaemon && k.controllerNamed {
		return errors.New("runtime.kubernetes.resources.controller sizes the pod of the controller the daemon launches, and controller: operator launches none: set controller: daemon or drop the key")
	}
	if k := file.Kubernetes; k != nil && cfg.ControllerLaunch != ControllerLaunchDaemon && k.Pod.ControllerServiceAccount != "" {
		return errors.New("runtime.kubernetes.pod.controller_service_account names the ServiceAccount of the pod of the controller the daemon launches, and controller: operator launches none: set controller: daemon or drop the key")
	}
	return nil
}

func resolveConsumerNames(file fileConfig, cfg *Config) error {
	if file.ConsumerNames == nil {
		cfg.ConsumerNames = consumernames.ModeFixed
		return nil
	}
	raw := *file.ConsumerNames
	mode, err := consumernames.ParseMode(raw)
	if raw == "" || err != nil {
		return fmt.Errorf("consumer_names must be 'fixed' or 'fresh' (got %q)", raw)
	}
	cfg.ConsumerNames = mode
	return nil
}

const controllerP0WithoutBroker = "setting controller_p0 changes nothing while dispatch_token_broker is not true: Dispatch lets the controller make work P0 only with a broker credential that proves the controller's session, and the daemon publishes that session only under dispatch_token_broker"

func resolveControllerP0(file fileConfig, cfg *Config) {
	cfg.ControllerP0 = file.ControllerP0 != nil && *file.ControllerP0
	if cfg.ControllerP0 && !cfg.DispatchTokenBroker {
		cfg.Warnings = append(cfg.Warnings, controllerP0WithoutBroker)
	}
}

func checkProviderKeyFiles(file fileConfig) error {
	if file.Kubernetes == nil {
		return nil
	}
	for index, key := range file.ProviderKeys {
		if key.File != "" {
			field := "provider_keys." + key.Env
			if tokenShaped(key.Env) {
				field = fmt.Sprintf("provider_keys entry %d", index+1)
			}
			return fmt.Errorf("%s names a file, which only runtime tmux reads: under runtime kubernetes a provider key is a key of the providers Secret", field)
		}
	}
	return nil
}

func checkTmuxProviderKeyNames(file fileConfig) error {
	if file.Kubernetes != nil {
		return nil
	}
	for _, key := range file.ProviderKeys {
		if why := runtime.PaneVariableRefusal(key.Env, ""); why != "" {
			return fmt.Errorf("provider_keys names %s: %s", key.Env, why)
		}
	}
	return nil
}

func checkSlackChannels(cfg Config) error {
	if cfg.ControllerLaunch == ControllerLaunchDaemon && cfg.Runtime.Kubernetes != nil && cfg.Runtime.Kubernetes.AgentSecrets != nil {
		return nil
	}
	for _, key := range slices.Sorted(maps.Keys(cfg.Projects)) {
		if len(cfg.Projects[key].SlackChannels) > 0 {
			return fmt.Errorf("%s.slack_channels needs controller: daemon and runtime.kubernetes.agent_secrets: Slack replies need the daemon-launched controller enrolled with the secrets broker, which grants it the Slack bot token (LEGION_SLACK_BOT_TOKEN)", projectField(key, cfg.Projects[key]))
		}
	}
	return nil
}

func durationShown(d time.Duration, name string) string {
	if text := d.String(); !tokenShaped(text) {
		return text
	}
	return name
}

func keyWithDuration(key string, d time.Duration) string {
	if text := d.String(); !tokenShaped(text) {
		return key + " (" + text + ")"
	}
	return key
}

func checkWorkerSilence(cfg Config) error {
	if cfg.WorkerSilence >= minWorkerSilence {
		return nil
	}
	return fmt.Errorf("%s is below the %s floor under it: a healthy phase worker that has not completed its phase is quiet for the 5m its phase reminder waits before it comes again (DEFAULT_STALL_LIMITS.reminderMs), so a shorter bound would send a second task for work the worker already holds, to a worker whose own reminder is about to start a turn",
		keyWithDuration("worker_silence_minutes", cfg.WorkerSilence), minWorkerSilence)
}

func checkWorkerBackground(cfg Config) error {
	if cfg.WorkerBackground > cfg.WorkerSilence {
		return nil
	}
	return fmt.Errorf("%s is at or below %s: the bound on background work a worker reports must be above the bound on its silence, since a shorter one would name a job that has barely begun and would race the repair that sends the same worker its phase's task again",
		keyWithDuration("worker_background_hours", cfg.WorkerBackground), keyWithDuration("worker_silence_minutes", cfg.WorkerSilence))
}

func resolveStage2(file fileConfig, configDir string, cfg *Config) error {
	cfg.DaemonURL = fmt.Sprintf("http://127.0.0.1:%d", cfg.Port)
	if file.DaemonURL != nil {
		normalized, err := baseURL(*file.DaemonURL, "daemon_url")
		if err != nil {
			return err
		}
		cfg.DaemonURL = normalized
	}

	if file.OmpInvocation != nil {
		cfg.OmpInvocation = *file.OmpInvocation
	}
	cfg.OmpLaunchPrefix = file.OmpLaunchPrefix
	cfg.ProviderKeys = file.ProviderKeys
	if file.Instructions != nil {
		cfg.InstructionsPath = underConfig(*file.Instructions, configDir)
		cfg.instructionsUnshaped = !pathShape(*file.Instructions)
	}
	if file.PlanGuidance != nil {
		cfg.PlanGuidancePath = underConfig(*file.PlanGuidance, configDir)
		cfg.planGuidanceUnshaped = !pathShape(*file.PlanGuidance)
	}

	switch {
	case file.WorkerStreamPort != nil:
		port := *file.WorkerStreamPort
		if port <= 0 {
			return errors.New("worker_stream_port must be a positive integer")
		}
		if port > 65535 {
			return errors.New("worker_stream_port must be at most 65535")
		}
		cfg.WorkerStreamPort = port
	case cfg.Port+1 > 65535:
		return fmt.Errorf("worker_stream_port defaults to port + 1 (%d), which is not a valid TCP port; set worker_stream_port", cfg.Port+1)
	default:
		cfg.WorkerStreamPort = cfg.Port + 1
	}
	if cfg.WorkerStreamPort == cfg.Port {
		return fmt.Errorf("worker_stream_port must differ from port (both %d)", cfg.Port)
	}

	for _, row := range topLevelKeys {
		if row.Positive != nil {
			row.Positive.resolve(row.Name, file, cfg)
		}
	}
	seconds := int64(cfg.WorkerBootTimeout / time.Second)
	if int64(cfg.WorkerBootRegistrationDeadlineIntervals) > maxTimerSeconds/seconds {
		return fmt.Errorf("worker_boot_timeout_seconds * worker_boot_registration_deadline_intervals must be at most %d", maxTimerSeconds)
	}

	if file.OperatorTokenFile != nil {
		cfg.OperatorTokenFile = underConfig(*file.OperatorTokenFile, configDir)
	}
	if file.StateTokenFile != nil {
		cfg.StateTokenFile = underConfig(*file.StateTokenFile, configDir)
	}
	if file.EnvoyURL != nil {
		if _, err := endpointURL(*file.EnvoyURL, "envoy_url"); err != nil {
			return err
		}
		cfg.EnvoyURL = *file.EnvoyURL
	}
	cfg.NatsURLs = file.NatsURLs
	if file.EnvoyTokenFile != nil {
		cfg.EnvoyTokenFile = underConfig(*file.EnvoyTokenFile, configDir)
	}
	if file.NatsNkeySeedFile != nil {
		cfg.NatsNkeySeedFile = underConfig(*file.NatsNkeySeedFile, configDir)
	}
	if file.NatsDaemonNkeySeedFile != nil {
		cfg.NatsDaemonNkeySeedFile = underConfig(*file.NatsDaemonNkeySeedFile, configDir)
	}
	if file.NatsDaemonServiceTokenFile != nil {
		cfg.NatsDaemonServiceTokenFile = underConfig(*file.NatsDaemonServiceTokenFile, configDir)
	}
	return nil
}
