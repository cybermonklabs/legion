// Copyright 2026 The Agent Substrate Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package preview manages preview feature gates enabled via the --preview flag.
//
// A binary calls New with its --preview values and passes the returned Gates
// to the code that checks them.
package preview

import (
	"maps"
	"slices"
)

// Gate identifies a gate-controlled preview feature.  Preview gates are
// disabled by default, except:
//   - when a gated feature becomes "stable" (aka GA)
//   - when a gated feature is removed
//
// In both cases, the gate is retained for a while (for compatibility with
// existing uses of the --preview flag), but the feature is either always
// enabled or totally disabled, respectively. Such gates are "vestigial".
type Gate string

// DocLink points to documentation for a preview gate, relative to
// docs/reference/.
type DocLink struct {
	Title string
	Path  string
}

// GateInfo describes a declared preview gate for runtime handling and
// generated documentation.
type GateInfo struct {
	// Name is the gate's identifier, populated by KnownGates.
	Name Gate
	// IntroducedIn is the minor release (vX.Y) that introduced this gate.
	IntroducedIn string
	// GraduatedIn is the minor release (vX.Y) in which the feature graduated
	// to default-on, or empty while the feature is still in preview.
	GraduatedIn string
	// ClientOptIn reports whether clients must opt in via the preview header.
	ClientOptIn bool
	Description string
	Docs        []DocLink
}

// Gates should always be named in UpperCamelCase.  Please keep this list
// sorted alphabetically by value.
const (
	// GateActorActivationUIDMetadata controls whether an ActorTemplate may
	// project ACTOR_METADATA_FIELD_ACTIVATION_UID.
	GateActorActivationUIDMetadata Gate = "ActorActivationUIDMetadata"

	// GateActorIPv6 controls whether IPv6 is added to actor networks.
	GateActorIPv6 Gate = "ActorIPv6"

	// GateAsyncTrash controls whether atelet retires actor directories and
	// superseded local snapshots into per-mount .trash directories for
	// background removal instead of deleting them synchronously. Even when
	// disabled, atelet sweeps leftover .trash entries in the background at
	// startup so rollbacks from a release with AsyncTrash enabled reclaim disk.
	GateAsyncTrash Gate = "AsyncTrash"

	// GateEgressClientCertificates controls HTTPS egress client authentication.
	GateEgressClientCertificates Gate = "EgressClientCertificates"

	// GateExternalVolumes controls whether external volumes are supported.
	GateExternalVolumes Gate = "ExternalVolumes"

	// GateGoldenEgressPolicy controls configuring a golden actor's egress policy on its template.
	GateGoldenEgressPolicy Gate = "GoldenEgressPolicy"

	// GateIngressCache controls whether the ingress router caches actor to
	// worker bindings and routes cache hits around ext_proc.
	GateIngressCache Gate = "IngressCache"

	// GatePerTemplateSnapshotLocation controls whether an ActorTemplate may
	// set snapshotConfig.storage_location. When disabled, the API rejects the
	// field and snapshots are stored under ate-api-server's
	// --snapshot-location.
	GatePerTemplateSnapshotLocation Gate = "PerTemplateSnapshotLocation"
)

// realGates maps all declared preview gates to their metadata. Run
// hack/update/codegen.sh after changing this map to update
// docs/reference/preview-gates.md.
var realGates = map[Gate]GateInfo{
	GateActorActivationUIDMetadata: {
		IntroducedIn: "v1.2",
		ClientOptIn:  true,
		Description:  "Lets a systemInfo volume's `actorMetadata` data source project `ACTOR_METADATA_FIELD_ACTIVATION_UID`, which identifies the actor's current run or restore.",
		Docs: []DocLink{
			{Title: "SystemInfo Volumes", Path: "api-guide.md#systeminfo-volumes"},
		},
	},
	GateActorIPv6: {
		IntroducedIn: "v1.1",
		Description: "Adds IPv6 to actor networks on workers whose Pods have an IPv6 address (required on IPv6-only clusters). " +
			"Actor networks retain their private IPv4 link for ingress, DNS, and wakeup probes, so applications must listen on IPv4 or a dual-stack socket.",
		Docs: []DocLink{
			{Title: "Egress Traffic", Path: "../guides/egress-traffic.md"},
		},
	},
	GateAsyncTrash: {
		IntroducedIn: "v1.2",
		Description: "Retires actor directories and superseded local snapshots into per-mount `.trash` directories for background removal instead of deleting them synchronously. " +
			"Even when disabled, `atelet` sweeps leftover `.trash` entries in the background at startup for rollback safety.",
		Docs: []DocLink{
			{Title: "Observability", Path: "../guides/observability.md"},
		},
	},
	GateEgressClientCertificates: {
		IntroducedIn: "v1.1",
		ClientOptIn:  true,
		Description:  "Enables HTTPS upstream client certificates and certificate-bound actor JWTs (`tls_effects`, `MintActorCertificate`, and `client_certificate_sha256` on `MintActorJwt`).",
		Docs: []DocLink{
			{Title: "MintActorCertificate", Path: "api-guide.md#mintactorcertificate"},
			{Title: "Actor JWTs", Path: "../guides/actor-jwts.md"},
		},
	},
	GateExternalVolumes: {
		IntroducedIn: "v1.0",
		ClientOptIn:  true,
		Description:  "Integrates Agent Substrate with Container Storage Interface (CSI) drivers to dynamically provision per-actor external volumes whose state persists across suspends and resumes.",
		Docs: []DocLink{
			{Title: "CSI Volumes", Path: "../guides/csi-volumes.md"},
			{Title: "Deploying CSI Drivers", Path: "../guides/csi-deployment.md"},
		},
	},
	GateGoldenEgressPolicy: {
		IntroducedIn: "v1.0",
		ClientOptIn:  true,
		Description:  "Lets an `ActorTemplate` define outbound network rules (`golden_egress_policy`) for the temporary golden actor while building its golden snapshot, without granting that network access to actors at runtime.",
		Docs: []DocLink{
			{Title: "Golden Egress Policy", Path: "api-guide.md#golden-egress-policy-goldenegresspolicy"},
		},
	},
	GateIngressCache: {
		IntroducedIn: "v1.1",
		Description: "Caches `<atespace>/<actor>` to worker IP bindings in `atenet-router` (`--atenet-dataplane=envoy`) so bodiless HTTP requests—and requests with a body that opt in via `x-ate-no-router-replay: true`—bypass `ext_proc`, " +
			"lowering ingress latency and reducing `ResumeActor` load on `ate-api-server`.",
		Docs: []DocLink{
			{Title: "Envoy Substrate Ingress Cache", Path: "../../cmd/dataplane/envoy/dynamic-modules/ingress-cache/README.md"},
		},
	},
	GatePerTemplateSnapshotLocation: {
		IntroducedIn: "v1.0",
		ClientOptIn:  true,
		Description:  "Lets each `ActorTemplate` store actor snapshots under its own object-storage URI prefix (`snapshot_config.storage_location`) instead of `ate-api-server`'s cluster-wide `--snapshot-location`.",
		Docs: []DocLink{
			{Title: "Snapshot Storage Layout", Path: "api-guide.md#snapshot-storage-layout"},
			{Title: "Snapshot storage", Path: "../guides/operator-install.md#snapshot-storage"},
		},
	},
}

// realKnownGates lists all declared preview gate names, sorted alphabetically.
var realKnownGates = slices.Sorted(maps.Keys(realGates))

// KnownGates returns metadata for all declared preview gates, sorted by name.
func KnownGates() []GateInfo {
	out := make([]GateInfo, len(realKnownGates))
	for i, name := range realKnownGates {
		g := realGates[name]
		g.Name = name
		g.Docs = slices.Clone(g.Docs)
		out[i] = g
	}
	return out
}
