#!/usr/bin/env python3
"""Retain and qualify the isolated build-producer and 13-test first-parent proof."""

import argparse
import hashlib
import importlib.util
import json
import math
import os
import re
import runpy
from pathlib import Path, PurePosixPath
import shutil
import subprocess
import sys
import tarfile
from urllib.parse import unquote, urlsplit
import zipfile

SOURCE = "6d288c5052f15dc81cd48636469f04c3a80a4173"
TREE = "a1577b13ba4d71a05f158bd8f8c4a2dd6294e04a"
BASE = "6a0183455203069d558b678318b6fc2754664e59"
BRANCH = "scratch/i7439-isolated-producers-6d28"
WORKFLOW = ".github/workflows/i7439-storestate-proof.yaml"
HELPER = ".github/scripts/i7439-storestate-proof.py"

BUILD_LABELS = (
    "//bazel/tools:go_cgo_stdlib_cache",
    "//bazel/tools:go_cgo_stdlib_check",
    "//bazel/tools:go_cgo_stdlib_zig_cache",
    "//bazel/tools:nats_server_config_reloader",
    "//bazel/tools:prepush_strace",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSession.Faults.AcceptIgnoresExpiry",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSession.Faults.AckNextSeq",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSession.Faults.CancelAppliedNeedsCancel",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSession.Faults.CancelKillsNothing",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSession.Faults.CompactFailedEndsAtOnce",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSession.Faults.CompactSplits",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSession.Faults.EndsTurnEarly",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSession.Faults.EndsTurnIgnored",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSession.Faults.LimitKillsNothing",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSession.Faults.ListsUnseenInput",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSession.Faults.ModelCallAfterEnd",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSession.Faults.NoLeaseCheck",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSession.Faults.OpenedAtPlanned",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSession.Faults.RunInDoubt",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSession.Link",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSession.Proofs",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSession.Props",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSession.Step",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSession.Types",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSession.Wire",
    "//packages/daemon/internal/core/agentsession/lean:Cores.AgentSessionCodec",
    "//packages/daemon/internal/core/agentsession/lean:step_agentsession_archive",
    "//packages/daemon/internal/core/agentsession/lean:step_agentsession_compare_go_tests",
    "//packages/daemon/internal/core/agentsession/lean:step_agentsession_fuzz_binary",
    "//packages/daemon/internal/core/agentsession/lean:step_agentsession_fuzz_compare",
    "//packages/daemon/internal/core/agentsession/lean:step_agentsession_go_tests",
    "//packages/daemon/internal/core/agentsession/lean:step_agentsession_seeded_compare",
    "//packages/envoy/cmd/dispatch:checkout_builds",
    "//packages/envoy/internal/dispatch/pmdoc/gen:differential_base",
    "//packages/envoy/internal/dispatch/pmdoc/gen:differential_head",
    "//packages/envoy/scripts:forced_order_intake_binaries",
    "//packages/envoy/scripts:forced_order_linked_binaries",
    "//packages/envoy/scripts:forced_order_v2_10_29_binaries",
    "//packages/envoy/scripts:lastseqfault_binaries",
    "//packages/envoy/scripts:lastseqfault_listener_binaries",
    "//packages/pi-legion:daemon_pane_programs",
    "//packages/pi-legion:repository_parser_docs_sources",
    "//packages/pi-legion:repository_parsers",
    "//packages/pi-legion:served_parsers",
)

TEST_LABELS = (
    "//packages/daemon/internal/core/agentsession/lean:step_agentsession_fixed_seed_test",
    "//packages/daemon/internal/core/agentsession/lean:step_agentsession_test",
    "//packages/daemon/internal/leakguard:leakguard_prepush_step_test",
    "//packages/envoy/infra/gcp:gcp_natslive_cluster_test",
    "//packages/envoy/infra/gcp:gcp_natslive_reload_test",
    "//packages/envoy/infra/gcp:gcp_natslive_route_ping_test",
    "//packages/envoy/infra/gcp:gcp_natslive_routecheck_connections_test",
    "//packages/envoy/infra/gcp:gcp_natslive_routecheck_log_test",
    "//packages/envoy/infra/gcp:gcp_natslive_routecheck_test",
    "//packages/envoy/infra/gcp:gcp_natslive_test",
    "//packages/envoy/infra/gcp:gcp_natslive_websocket_roll_test",
    "//packages/envoy/scripts:forced_order_v2_10_29_test",
    "//tools/models/internal/runner:runner_buildgo_test",
)

PREBUILD = [*BUILD_LABELS, *TEST_LABELS]

LEAN_MODULES = tuple(
    label for label in BUILD_LABELS
    if label.startswith("//packages/daemon/internal/core/agentsession/lean:Cores.")
)

PRODUCER_MNEMONICS = {
    "GoCgoStdlibCache",
    "ExtractGoModuleProxy",
    "PrepushStrace",
    "LakeModule",
    "DispatchCheckoutBuilds",
    "PmdocDifferentialHead",
    "PmdocDifferentialBase",
    "ForcedOrderBinaries",
    "HookedTestBinaries",
    "DaemonPane",
    "RepositoryParsers",
    "ServedParsers",
}

EXPECTED_PRODUCERS = {
    "//bazel/tools:go_cgo_stdlib_cache": "GoCgoStdlibCache",
    "//bazel/tools:prepush_strace": "PrepushStrace",
    **{module: "LakeModule" for module in LEAN_MODULES},
    "//packages/envoy/cmd/dispatch:checkout_builds": "DispatchCheckoutBuilds",
    "//packages/envoy/internal/dispatch/pmdoc/gen:differential_head": "PmdocDifferentialHead",
    "//packages/envoy/internal/dispatch/pmdoc/gen:differential_base": "PmdocDifferentialBase",
    "//packages/envoy/scripts:forced_order_intake_binaries": "ForcedOrderBinaries",
    "//packages/envoy/scripts:forced_order_linked_binaries": "ForcedOrderBinaries",
    "//packages/envoy/scripts:forced_order_v2_10_29_binaries": "ForcedOrderBinaries",
    "//packages/envoy/scripts:lastseqfault_binaries": "HookedTestBinaries",
    "//packages/envoy/scripts:lastseqfault_listener_binaries": "HookedTestBinaries",
    "//packages/pi-legion:daemon_pane_programs": "DaemonPane",
    "//packages/pi-legion:repository_parsers": "RepositoryParsers",
    "//packages/pi-legion:served_parsers": "ServedParsers",
}

EXPECTED_EXTERNAL_PRODUCERS = {
    "nats_config_reloader_proxy": ("ExtractGoModuleProxy", ":proxy"),
    "pmdoc_head_proxy": ("ExtractGoModuleProxy", ":proxy"),
    "pmdoc_base_proxy": ("ExtractGoModuleProxy", ":proxy"),
}

TARGET_COMPLETION_ONLY = {
    "//bazel/tools:go_cgo_stdlib_check": "output group check of //bazel/tools:go_cgo_stdlib_cache",
    "//bazel/tools:go_cgo_stdlib_zig_cache": "output group zig_cache of //bazel/tools:go_cgo_stdlib_cache",
    "//bazel/tools:nats_server_config_reloader": "consumes @nats_config_reloader_proxy//:proxy ExtractGoModuleProxy action",
    "//packages/daemon/internal/core/agentsession/lean:step_agentsession_archive": "consumes LakeModule outputs",
    "//packages/daemon/internal/core/agentsession/lean:step_agentsession_compare_go_tests": "string-transition consumer of :step_agentsession_link and LakeModule outputs",
    "//packages/daemon/internal/core/agentsession/lean:step_agentsession_fuzz_binary": "string-transition consumer of :step_agentsession_link and LakeModule outputs",
    "//packages/daemon/internal/core/agentsession/lean:step_agentsession_fuzz_compare": "sh_binary artifact materialization only; do not bazel run",
    "//packages/daemon/internal/core/agentsession/lean:step_agentsession_go_tests": "string-transition consumer of :step_agentsession_link and LakeModule outputs",
    "//packages/daemon/internal/core/agentsession/lean:step_agentsession_seeded_compare": "sh_binary artifact materialization only; do not bazel run",
    "//packages/pi-legion:repository_parser_docs_sources": "filegroup propagating //packages/pi-legion:repository_parsers default runfiles",
}

PRODUCER_DECLARATIONS = (
    ("GoCgoStdlibCache", "bazel/go/stdlib_cache.bzl", 4, 1600,
     ('return {"cpu": 4, "memory": 1600}', 'resource_set = _cgo_resources',
      'execution_requirements = {"block-network": "1"}', 'mnemonic = "GoCgoStdlibCache"')),
    ("ExtractGoModuleProxy", "bazel/go/module_proxy.bzl", None, None,
     ('execution_requirements = {"block-network": "1"}', 'mnemonic = "ExtractGoModuleProxy"')),
    ("PrepushStrace", "bazel/tools/prepush_strace.bzl", None, None,
     ('execution_requirements = {"block-network": "1"}', 'mnemonic = "PrepushStrace"')),
    ("LakeModule", "packages/daemon/internal/core/agentsession/lean/cores.bzl", None, None,
     ('execution_requirements = {"block-network": ""}', 'mnemonic = "LakeModule"')),
    ("DispatchCheckoutBuilds", "packages/envoy/cmd/dispatch/checkout_builds.bzl", 2, 5800,
     ('return {"cpu": 2, "memory": 5800}', 'resource_set = _checkout_builds_resources',
      'execution_requirements = {"block-network": "1"}', 'mnemonic = "DispatchCheckoutBuilds"')),
    ("PmdocDifferentialHead", "packages/envoy/internal/dispatch/pmdoc/gen/differential.bzl", 1, 1100,
     ('return {"cpu": 1, "memory": 1100}', 'resource_set = _build_resources',
      'execution_requirements = {"block-network": "1"}', '"PmdocDifferentialHead"')),
    ("PmdocDifferentialBase", "packages/envoy/internal/dispatch/pmdoc/gen/differential.bzl", 1, 1100,
     ('return {"cpu": 1, "memory": 1100}', 'resource_set = _build_resources',
      'execution_requirements = {"block-network": "1"}', '"PmdocDifferentialBase"')),
    ("ForcedOrderBinaries", "packages/envoy/scripts/forced-order.bzl", 2, 3300,
     ('return {"cpu": 2, "memory": 3300}', 'resource_set = _build_resources',
      'execution_requirements = {"block-network": "1"}', 'mnemonic = "ForcedOrderBinaries"')),
    ("HookedTestBinaries", "packages/envoy/scripts/hooked_binaries.bzl", 2, 4000,
     ('return {"cpu": 2, "memory": 4000}', 'resource_set = _hooked_test_binaries_resources',
      'execution_requirements = {"block-network": "1"}', 'mnemonic = "HookedTestBinaries"')),
    ("DaemonPane", "packages/pi-legion/scripts/skill-scenarios/daemon-pane.bzl", None, None,
     ('execution_requirements = {"block-network": "1"}', 'mnemonic = "DaemonPane"')),
    ("RepositoryParsers", "packages/pi-legion/scripts/skill-scenarios/served-parsers.bzl", None, None,
     ('execution_requirements = {"block-network": "1"}', '"RepositoryParsers"')),
    ("ServedParsers", "packages/pi-legion/scripts/skill-scenarios/served-parsers.bzl", None, None,
     ('execution_requirements = {"block-network": "1"}', '"ServedParsers"')),
)

MINIMUM_CPU = max(row[2] for row in PRODUCER_DECLARATIONS if row[2] is not None)
MINIMUM_MEMORY_MB = max(row[3] for row in PRODUCER_DECLARATIONS if row[3] is not None)

DECLARATIONS = {
    "//packages/daemon/internal/core/agentsession/lean:step_agentsession_fixed_seed_test": {
        "kind": "lean_fixed_seed",
        "shards": 1,
        "rule_class": "sh_test",
        "size": "small",
        "timeout": "short",
        "tags": ["deadline:60"],
        "args": [
            "60", "$(rootpath //bazel/tools:with-tools.sh)", "fixed-seed", "9756", "600",
            "^TestStepAgreesWithLean$$", "$(rlocationpath entries/step-agentsession.json)",
            "$(rlocationpaths :step_agentsession_compare_go_tests)",
        ],
        "deadline_seconds": [60],
        "services": [],
        "target_compatible_with": [],
        "exec_compatible_with": [],
        "runner_requirements": ["linux-sandbox", "linux-sandbox-network-isolation"],
        "fixed_seed": {"base": 9756, "count": 600, "test": "^TestStepAgreesWithLean$"},
        "evidence_limit": "Native Lean fixed-seed comparison uses entry-test.sh seed-count, zero-difference and planted-difference control evidence; Bazel's synthetic shell XML holds no child-case census.",
    },
    "//packages/daemon/internal/core/agentsession/lean:step_agentsession_test": {
        "kind": "lean_entry",
        "shards": 1,
        "rule_class": "sh_test",
        "size": "small",
        "timeout": "short",
        "tags": ["deadline:60"],
        "args": [
            "60", "$(rootpath //bazel/tools:with-tools.sh)", "entry", "60",
            "$(rlocationpath entries/step-agentsession.json)", "$(rlocationpaths :step_agentsession_go_tests)",
        ],
        "deadline_seconds": [60],
        "services": [],
        "target_compatible_with": [],
        "exec_compatible_with": [],
        "runner_requirements": ["linux-sandbox", "linux-sandbox-network-isolation"],
        "entry_file": "packages/daemon/internal/core/agentsession/lean/entries/step-agentsession.json",
        "entry_packages": [
            "packages/daemon/internal/core/agentsession/leancopy",
            "packages/daemon/internal/core/agentsession/leancopy/leanlink",
        ],
        "evidence_limit": "Native Lean entry comparison uses entry-test.sh and leancores verdict output over step-agentsession.json; Bazel's synthetic shell XML holds no child-case census.",
    },
    "//packages/daemon/internal/leakguard:leakguard_prepush_step_test": {
        "kind": "go_case_cap_dynamic",
        "shards": 1,
        "rule_class": "sh_test",
        "size": "medium",
        "timeout": "moderate",
        "tags": ["go-case-cap", "x86_64"],
        "args": [
            "$(rootpath :leakguard_prepush_step_test_inner)", "-test.paniconexit0",
            "-test.run", "^TestPush(Step|esOutsideTheWrappers)",
            "-test.skip",
            "^(TestPushStepEndsEveryProcessOfTheSession|TestPushStepBoundsItsOwnGit|TestPushStepKeepsAFailItHoldsAtTheBound|TestPushStepKeepsAFailItPrinted|TestPushStepLetsAPushGoOnWhenItCannotFinish|TestPushStepPrintsEachCommitTheBoundLeftUnrun)$$",
        ],
        "deadline_seconds": [],
        "services": [],
        "target_compatible_with": [],
        "exec_compatible_with": [],
        "runner_requirements": ["linux-sandbox", "linux-sandbox-network-isolation"],
        "case_caps_fragment": "bazel/casecap/fragments/packages/daemon/internal/leakguard/leakguard_prepush_step_test.tsv",
        "run_pattern": "^TestPush(Step|esOutsideTheWrappers)",
        "skip_pattern": "^(TestPushStepEndsEveryProcessOfTheSession|TestPushStepBoundsItsOwnGit|TestPushStepKeepsAFailItHoldsAtTheBound|TestPushStepKeepsAFailItPrinted|TestPushStepLetsAPushGoOnWhenItCannotFinish|TestPushStepPrintsEachCommitTheBoundLeftUnrun)$",
        "evidence_limit": "Dynamic -test.run/-test.skip regex selection; exact top-level child census is validated from the executed Go binary's XML and complete framed case-cap record together with the original regex and fragment caps rather than a fabricated static list.",
    },
    "//packages/envoy/infra/gcp:gcp_natslive_cluster_test": {
        "kind": "go_case_cap_static",
        "shards": 1,
        "rule_class": "sh_test",
        "size": "small",
        "timeout": "short",
        "tags": ["deadline:60", "go-case-cap", "no-test-services"],
        "args": [
            "60", "$(rootpath //bazel/tools:with-tools.sh)",
            "$(rootpath :gcp_natslive_cluster_test_inner)", "-test.paniconexit0",
            "-test.run", "^(TestClusteredNatsHubCluster)$$",
        ],
        "deadline_seconds": [60],
        "services": [],
        "target_compatible_with": [],
        "exec_compatible_with": [],
        "runner_requirements": ["linux-sandbox", "linux-sandbox-network-isolation"],
        "case_caps_fragment": None,
        "static_cases": {"TestClusteredNatsHubCluster": 60},
    },
    "//packages/envoy/infra/gcp:gcp_natslive_reload_test": {
        "kind": "go_case_cap_static",
        "shards": 1,
        "rule_class": "sh_test",
        "size": "small",
        "timeout": "short",
        "tags": ["deadline:60", "go-case-cap", "no-test-services"],
        "args": [
            "60", "$(rootpath //bazel/tools:with-tools.sh)",
            "$(rootpath :gcp_natslive_reload_test_inner)", "-test.paniconexit0",
            "-test.run", "^(TestClusteredNatsHubReload)$$",
        ],
        "deadline_seconds": [60],
        "services": [],
        "target_compatible_with": [],
        "exec_compatible_with": [],
        "runner_requirements": ["linux-sandbox", "linux-sandbox-network-isolation"],
        "case_caps_fragment": None,
        "static_cases": {"TestClusteredNatsHubReload": 60},
    },
    "//packages/envoy/infra/gcp:gcp_natslive_route_ping_test": {
        "kind": "go_case_cap_static",
        "shards": 1,
        "rule_class": "sh_test",
        "size": "small",
        "timeout": "short",
        "tags": ["deadline:60", "go-case-cap", "no-test-services"],
        "args": [
            "60", "$(rootpath //bazel/tools:with-tools.sh)",
            "$(rootpath :gcp_natslive_route_ping_test_inner)", "-test.paniconexit0",
            "-test.run", "^(TestClusteredNatsHubRoutesKeepTheirPingBesideACallout)$$",
        ],
        "deadline_seconds": [60],
        "services": [],
        "target_compatible_with": [],
        "exec_compatible_with": [],
        "runner_requirements": ["linux-sandbox", "linux-sandbox-network-isolation"],
        "case_caps_fragment": None,
        "static_cases": {"TestClusteredNatsHubRoutesKeepTheirPingBesideACallout": 60},
    },
    "//packages/envoy/infra/gcp:gcp_natslive_routecheck_connections_test": {
        "kind": "go_case_cap_static",
        "shards": 1,
        "rule_class": "sh_test",
        "size": "small",
        "timeout": "short",
        "tags": ["deadline:60", "go-case-cap", "no-test-services"],
        "args": [
            "60", "$(rootpath //bazel/tools:with-tools.sh)",
            "$(rootpath :gcp_natslive_routecheck_test_inner)", "-test.paniconexit0",
            "-test.run", "^(TestRouteCheckConnections)$$", "-test.parallel", "8",
        ],
        "deadline_seconds": [60],
        "services": [],
        "target_compatible_with": [],
        "exec_compatible_with": [],
        "runner_requirements": ["linux-sandbox", "linux-sandbox-network-isolation"],
        "case_caps_fragment": None,
        "static_cases": {"TestRouteCheckConnections": 60},
    },
    "//packages/envoy/infra/gcp:gcp_natslive_routecheck_log_test": {
        "kind": "go_case_cap_static",
        "shards": 1,
        "rule_class": "sh_test",
        "size": "small",
        "timeout": "short",
        "tags": ["deadline:60", "go-case-cap", "no-test-services"],
        "args": [
            "60", "$(rootpath //bazel/tools:with-tools.sh)",
            "$(rootpath :gcp_natslive_routecheck_test_inner)", "-test.paniconexit0",
            "-test.run", "^(TestRouteCheckLogs)$$", "-test.parallel", "8",
        ],
        "deadline_seconds": [60],
        "services": [],
        "target_compatible_with": [],
        "exec_compatible_with": [],
        "runner_requirements": ["linux-sandbox", "linux-sandbox-network-isolation"],
        "case_caps_fragment": None,
        "static_cases": {"TestRouteCheckLogs": 60},
    },
    "//packages/envoy/infra/gcp:gcp_natslive_routecheck_test": {
        "kind": "go_case_cap_static",
        "shards": 1,
        "rule_class": "sh_test",
        "size": "small",
        "timeout": "short",
        "tags": ["deadline:60", "go-case-cap", "no-test-services"],
        "args": [
            "60", "$(rootpath //bazel/tools:with-tools.sh)",
            "$(rootpath :gcp_natslive_routecheck_test_inner)", "-test.paniconexit0",
            "-test.run", "^(TestRouteCheckPeers)$$", "-test.parallel", "8",
        ],
        "deadline_seconds": [60],
        "services": [],
        "target_compatible_with": [],
        "exec_compatible_with": [],
        "runner_requirements": ["linux-sandbox", "linux-sandbox-network-isolation"],
        "case_caps_fragment": None,
        "static_cases": {"TestRouteCheckPeers": 60},
    },
    "//packages/envoy/infra/gcp:gcp_natslive_test": {
        "kind": "go_case_cap_dynamic",
        "shards": 1,
        "rule_class": "sh_test",
        "size": "small",
        "timeout": "short",
        "tags": ["deadline:60", "go-case-cap", "no-test-services"],
        "args": [
            "60", "$(rootpath //bazel/tools:with-tools.sh)", "--tagged",
            "$(rootpath //tools/tagged-tests)", "natslive", "packages/envoy/infra/gcp",
            "$(rootpath :gcp_natslive_test_inner)", "-test.paniconexit0", "-test.skip",
            "^(TestClusteredNatsHubCluster|TestClusteredNatsHubReload|TestClusteredNatsHubRoutesKeepTheirPingBesideACallout|TestClusteredNatsHubWebsocketSequentialRollDurability|TestRouteCheckPeers|TestRouteCheckLogs|TestRouteCheckConnections)$$",
        ],
        "deadline_seconds": [60],
        "services": [],
        "target_compatible_with": [],
        "exec_compatible_with": [],
        "runner_requirements": ["linux-sandbox", "linux-sandbox-network-isolation"],
        "case_caps_fragment": None,
        "run_pattern": None,
        "skip_pattern": "^(TestClusteredNatsHubCluster|TestClusteredNatsHubReload|TestClusteredNatsHubRoutesKeepTheirPingBesideACallout|TestClusteredNatsHubWebsocketSequentialRollDurability|TestRouteCheckPeers|TestRouteCheckLogs|TestRouteCheckConnections)$",
        "evidence_limit": "Runtime --tagged natslive selection with -test.skip exclusion; exact top-level child census is validated from the executed Go binary's XML and complete framed case-cap record together with the original skip regex and default 60s cap rather than a fabricated static list.",
    },
    "//packages/envoy/infra/gcp:gcp_natslive_websocket_roll_test": {
        "kind": "go_case_cap_static",
        "shards": 1,
        "rule_class": "sh_test",
        "size": "small",
        "timeout": "short",
        "tags": ["deadline:60", "go-case-cap", "no-test-services"],
        "args": [
            "60", "$(rootpath //bazel/tools:with-tools.sh)",
            "$(rootpath :gcp_natslive_websocket_roll_test_inner)", "-test.paniconexit0",
            "-test.run", "^(TestClusteredNatsHubWebsocketSequentialRollDurability)$$",
        ],
        "deadline_seconds": [60],
        "services": [],
        "target_compatible_with": [],
        "exec_compatible_with": [],
        "runner_requirements": ["linux-sandbox", "linux-sandbox-network-isolation"],
        "case_caps_fragment": None,
        "static_cases": {"TestClusteredNatsHubWebsocketSequentialRollDurability": 60},
    },
    "//packages/envoy/scripts:forced_order_v2_10_29_test": {
        "kind": "forced_order_sharded",
        "shards": 5,
        "rule_class": "sh_test",
        "size": "small",
        "timeout": "short",
        "tags": ["cpu:2"],
        "args": [
            "packages/envoy", "github.com/sjawhar/envoy",
            "$(rootpath :forced_order_v2_10_29_binaries)", "$(rootpath //bazel/go:test2json)",
            "-", "./consumernames",
        ],
        "deadline_seconds": [],
        "services": [],
        "target_compatible_with": [],
        "exec_compatible_with": [],
        "runner_requirements": ["linux-sandbox", "linux-sandbox-network-isolation"],
        "package_import": "github.com/sjawhar/envoy/consumernames",
        "evidence_limit": "Native 5-shard forced-order-run.sh executes Go -test.list '^TestForcedOrder' dynamically per shard; exact child count comes from the built test binary's runtime listing, qualified by every shard's retained test2json .jsonl events and zero skip/fail status.",
    },
    "//tools/models/internal/runner:runner_buildgo_test": {
        "kind": "go_case_cap_static",
        "shards": 1,
        "rule_class": "sh_test",
        "size": "medium",
        "timeout": "moderate",
        "tags": ["deadline:180", "go-case-cap"],
        "args": [
            "180", "$(rootpath //bazel/tools:with-tools.sh)",
            "$(rootpath :runner_buildgo_test_inner)", "-test.paniconexit0", "-test.run",
            "^(TestAFailedCgoHandOffFailsEveryEntryOfItsTree|TestBuildGoLeavesRunsGoTestNothingToCompile|TestBuildGoStartsTestMainWithDeepInputsButRunsNoTest|TestLeanGoCheckCompilesAgainstLakeOutput|TestLinkedLeanBuildGoLinksTheLakeOutput|TestLinkedLeanFaultsStayWithinTheirInputs)$$",
        ],
        "deadline_seconds": [180],
        "services": [],
        "target_compatible_with": [],
        "exec_compatible_with": [],
        "runner_requirements": ["linux-sandbox", "linux-sandbox-network-isolation"],
        "case_caps_fragment": None,
        "static_cases": {
            "TestAFailedCgoHandOffFailsEveryEntryOfItsTree": 60,
            "TestBuildGoLeavesRunsGoTestNothingToCompile": 60,
            "TestBuildGoStartsTestMainWithDeepInputsButRunsNoTest": 60,
            "TestLeanGoCheckCompilesAgainstLakeOutput": 60,
            "TestLinkedLeanBuildGoLinksTheLakeOutput": 60,
            "TestLinkedLeanFaultsStayWithinTheirInputs": 60,
        },
    },
}

for _target, _declaration in DECLARATIONS.items():
    _kind = _declaration["kind"]
    if _kind.startswith("lean_"):
        _env = {
            "LEANCORES": "$(rlocationpath //packages/daemon/internal/core/agentsession/lean/leancores)",
            "LEGION_GO_PROXY": "$(rlocationpath @go_module_proxy//:proxy)",
            "LEGION_TOOL_FILES": "LEGION_GO_PROXY MODELS_LAKE",
            "LEGION_TOOL_PATH": "$(rlocationpath //bazel/tools:go) $(rlocationpath //bazel/tools:lean) $(rlocationpath //bazel/tools:lake) $(rlocationpath @tar//:tar)",
            "LEGION_WRAPPED_TEST": "$(rlocationpath :entry-test.sh)",
            "MODELS_LAKE": "$(rlocationpath //bazel/tools:lake)",
        }
    elif _kind == "forced_order_sharded":
        _env = {
            "GO_TEST_TIMEOUT": "10m",
            "LEGION_TOOL_PATH": "$(rlocationpath //bazel/tools:jq)",
            "LEGION_WRAPPED_TEST": "$(rlocationpath :forced-order-run.sh)",
        }
    else:
        _env = {
            "GO_TEST_RUN_FROM_BAZEL": "1",
            "LEGION_CASE_CAPS": "default",
            "LEGION_CASE_CAP_CHECK": "$(rlocationpath //bazel/casecap:check)",
            "LEGION_CASE_CAP_TARGET": _target,
            "LEGION_WRAPPED_TEST": "$(rlocationpath //bazel/go:wrapper.sh)",
        }
        if _target.startswith("//packages/envoy/infra/gcp:"):
            _env.update({
                "CLUSTERED_HUB_EXPORTER": "$(rlocationpath //bazel/tools:prometheus_nats_exporter)",
                "CLUSTERED_HUB_HELM": "$(rlocationpath //bazel/tools:helm)",
                "CLUSTERED_HUB_NATS_SERVER": "$(rlocationpath //bazel/tools:nats_server_2_15_4)",
                "CLUSTERED_HUB_RELOADER": "$(rlocationpath //bazel/tools:nats_server_config_reloader)",
                "ENVOY_TEST_BINARIES": '{"binaries":[{"flags":[],"path":"$(rlocationpath //packages/envoy/cmd/listener)"},{"flags":["-ldflags","-X main.identityGiveUpBuild=none"],"path":"$(rlocationpath //packages/envoy/cmd/listener:listener_test_identity_armed)"}],"command":"envoy-listener"}',
                "LEGION_TOOL_FILES": "CLUSTERED_HUB_EXPORTER CLUSTERED_HUB_HELM CLUSTERED_HUB_NATS_SERVER CLUSTERED_HUB_RELOADER",
            })
        elif _target == "//packages/daemon/internal/leakguard:leakguard_prepush_step_test":
            _env.update({
                "LEGION_CASE_CAPS": "$(rlocationpath //bazel/casecap/fragments:packages/daemon/internal/leakguard/leakguard_prepush_step_test.tsv)",
                "LEGION_PREPUSH_FIXTURE": "$(rlocationpath //packages/daemon/cmd/legion:legion_prepush_fixture)",
                "LEGION_PREPUSH_STRACE": "$(rlocationpath //bazel/tools:prepush_strace)",
                "LEGION_TEST_GIT": "$(rlocationpath //bazel/tools:git)",
                "LEGION_TOOL_FILES": "LEGION_PREPUSH_STRACE LEGION_TEST_GIT",
                "LEGION_TOOL_PATH": "$(rlocationpath //bazel/tools:git) $(rlocationpath //bazel/tools:jj)",
            })
        elif _target == "//tools/models/internal/runner:runner_buildgo_test":
            _env.update({
                "CC": "$(rlocationpath //bazel/tools:zig-cc.sh)",
                "CGO_ENABLED": "1",
                "LEGION_GO_PROXY": "$(rlocationpath @go_module_proxy//:proxy)",
                "LEGION_GO_SEEDCACHE": "$(rlocationpath //bazel/go/internal/seedcache)",
                "LEGION_GO_STDLIB": "$(rlocationpath //bazel/tools:go_cgo_stdlib_cache)",
                "LEGION_TEST_GIT": "$(rlocationpath //bazel/tools:git)",
                "LEGION_TOOL_FILES": "CC LEGION_GO_PROXY LEGION_GO_SEEDCACHE LEGION_GO_STDLIB LEGION_TEST_GIT LEGION_ZIG LEGION_ZIG_CACHE",
                "LEGION_TOOL_PATH": "$(rlocationpath //bazel/tools:git) $(rlocationpath //bazel/tools:go) $(rlocationpath //bazel/tools:go)",
                "LEGION_ZIG": "$(rlocationpath //bazel/tools:zig)",
                "LEGION_ZIG_CACHE": "$(rlocationpath //bazel/tools:go_cgo_stdlib_zig_cache)",
            })
        else:
            raise ValueError("Missing original wrapper environment: " + _target)
    _declaration["env"] = _env
    _declaration["env_inherit"] = []
del _target, _declaration, _kind, _env

STATIC_CASE_CAPS = {
    target: declaration["static_cases"]
    for target, declaration in DECLARATIONS.items()
    if declaration["kind"] == "go_case_cap_static"
}
STATIC_CASES = {target: list(caps) for target, caps in STATIC_CASE_CAPS.items()}

EXPECTED_SHARD_COORDINATES = {
    (target, 1, shard, 1)
    for target, declaration in DECLARATIONS.items()
    for shard in range(1, declaration["shards"] + 1)
}

MECHANISMS = (
    ".bazelrc", ".bazelversion", "MODULE.bazel", "MODULE.bazel.lock", ".github/ci-tools.yaml",
    ".github/actions/setup-bazel", ".github/scripts/ci-tools.sh",
    ".github/scripts/ci-build-and-test.sh", ".github/scripts/ci-failed-targets.py",
    ".github/scripts/ci-oom-kills.sh", ".github/workflows/ci.yaml",
    "bazel/go", "bazel/sh", "bazel/tools", "bazel/casecap",
    "bazel/test-case-exceptions.tsv", "patches/rules_go-case-cap.patch", "bazel/patches",
    "bazel/change_base.bzl", "bazel/stage-change-base.py", "bazel/change-base.sh", "bazel/change-base-archive.sh",
    "packages/daemon/internal/core/agentsession/lean", "packages/daemon/internal/leakguard",
    "packages/envoy/cmd/dispatch/checkout_builds.bzl", "packages/envoy/infra/gcp",
    "packages/envoy/internal/dispatch/pmdoc/gen", "packages/envoy/scripts",
    "packages/pi-legion/scripts/skill-scenarios", "tools/models/internal/runner",
)

INPUT_BINDINGS = {
    "accepted_manifest_sha256": "e71a2b24c81943ac5c853951a8cef14084f51a6f785c12d497af50e3a98bcb3e",
    "inventory_file_sha256": "393dc737c2b6935a80fc807cc7179a0955431bd1d90333ff894ea19755509e3d",
    "inventory_selected_rows_jq_cS_sha256": "eaa971d68e40978c63e882307efe7260ccbdb8281b8841bb34704c6bad4fa7cf",
    "retained_compact_graph_sha256": "ade3eb9fb32de12e6114cf28f1c01ee3793c6ce294e758aa9546ef4d5543fe14",
}

SOURCE_DECLARATION_SHA256 = {
    ".bazelrc": "2ec9ff11259d6e0357e9f28933f0cab16f540d5ad3310cea6e1c88e9ce19f5cc",
    "MODULE.bazel": "9ad353544e3ade425b404b6eba37f88127494cd7cd6c29f5891d95ab38c026c2",
    "bazel/go/stdlib_cache.bzl": "2017b637964a96e627941f3f0a8be5d6f7e4553781300facbcc6773c17e41297",
    "bazel/go/module_proxy.bzl": "2b162143e08b98d5d5f23acea923d3d196105f079d48fbe93f0ffd3855f5f221",
    "bazel/tools/prepush_strace.bzl": "90977f14f64fff09ef405e1227475304f9da7894f24b0ca7c62440f9dbbdb9a1",
    "packages/daemon/internal/core/agentsession/lean/cores.bzl": "7aa5dd4a45121da92fdd56d7ac139a8e21cc7d23d44b2c9f3d030dddd9a6b27e",
    "packages/daemon/internal/core/agentsession/lean/modules.bzl": "061f8fdc8d87da2450e7e7d3a19c18a069675a5864f16953aebf8d0efef683f6",
    "packages/daemon/internal/core/agentsession/lean/entry-test.sh": "0b1b10a5621b4b8cbafb7a28844a203958c6fe0d4c9d24e36d7fc490997f526e",
    "packages/daemon/internal/core/agentsession/lean/entries/step-agentsession.json": "3b8bbd1f5bb7344cc2c102eaf80fb64df55bfccf79c382fb034f89fcbfd7af4a",
    "packages/daemon/internal/core/agentsession/lean/BUILD.bazel": "6f4f2548124774c557443bc5baa86e1a6a4426d6d84c362247b5b486187d682c",
    "packages/daemon/internal/leakguard/BUILD.bazel": "2f06aacfc268d24777ce7550a1fc73efd63718afd7cdbe45b0d6fa806b50a049",
    "packages/envoy/infra/gcp/BUILD.bazel": "2835beb78df012637a8017ce12d36dad66ea15b5017af081b5a3a7d433c4f94f",
    "packages/envoy/scripts/BUILD.bazel": "f11345be08b85089a44b1a5b5b66bdff96e8b943dffd5e24753b23bde564a0d8",
    "tools/models/internal/runner/BUILD.bazel": "07676db9df2acf93e0721cbefaea2ee56259278422840191c036780556f6dfaf",
    "packages/envoy/cmd/dispatch/checkout_builds.bzl": "34e688c56d7658341c6f1ab12a5c6f7773246520df945b4a51b794cdb3c4a460",
    "packages/envoy/internal/dispatch/pmdoc/gen/differential.bzl": "21e9422e7caab01cb56e77998ee963ec151b3e6689761dbfb49653c6fa592cd2",
    "packages/envoy/scripts/forced-order.bzl": "8aacf28bf3283e8001b344db11e34f39c8a1027f37720fca819911dc5306a3d0",
    "packages/envoy/scripts/hooked_binaries.bzl": "8bf46c20a78b282f7fb1ff6681a4762301f0586394d354340d22e983d5b1ba66",
    "packages/pi-legion/scripts/skill-scenarios/daemon-pane.bzl": "2e34942f799bdf9cbd54b2fda44cb14014be9b24bbb1de3798a3802e913d29ad",
    "packages/pi-legion/scripts/skill-scenarios/served-parsers.bzl": "63c58801381da227404469f92c022e2c055dc52a6198b3e2c9330cab3b092bb4",
    "packages/envoy/scripts/forced-order-run.sh": "8ea9be88820e8ec2576dea7f93ac21ee472d93fa71f9ef1496d50f7e6cc38fab",
    "bazel/go/wrapper.sh": "29b84004db0fcf06ca622085d562accb23d68a7fcbfc5e57f5da96c33e8acf41",
    "bazel/go/required-cases-check.sh": "dc7724c172071fa9bac4017f00bebdb1df718b60aa1af3823e3d7bcdfb360497",
    "bazel/casecap/check.go": "920e34f339d46349c042ed0e5a6826b1fb0f5b65ee6d1db19bf955b79ea40d77",
    ".github/scripts/ci-failed-targets.py": "53c227973de145477b638df62a2261631e05adf7ae01ea5004a96b39e26e27bc",
    ".github/actions/setup-bazel/sandbox.bazelrc": "5803f82d3142de348a58cd4422bd63d4e38f14a95c80540ad63dcae7cb11300b",
}

GO_CASE_NAME = re.compile(r"^(?:Test|Fuzz|Example)[A-Za-z0-9_]*$")
FORCED_ORDER_CASE_NAME = re.compile(r"^TestForcedOrder[A-Za-z0-9_]*$")
LEAN_COMPARE_LINE = re.compile(
    r"^leancompare: target=(?P<target>\S+) seeds=(?P<seeds>[0-9]+) differences=(?P<differences>[0-9]+) "
    r"first_seed=(?P<first>[0-9]+) last_seed=(?P<last>[0-9]+) seconds=(?P<seconds>[0-9]+)$"
)


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def save(path, value):
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + "\n", encoding="utf-8")


def load(path):
    return json.loads(path.read_text(encoding="utf-8"))


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def label(value):
    if value.startswith("@@//"):
        return value[2:]
    return value


def external_repo_key(value):
    if not value.startswith("@") or "//" not in value:
        return None
    repo, _, target = value.partition("//")
    suffix = repo.lstrip("@").rsplit("+", 1)[-1]
    return suffix, "//" + target


def git(workspace, *arguments):
    return subprocess.check_output(["git", *arguments], cwd=workspace)


def read_cap_fragment(path):
    caps = {}
    previous = ""
    for line_no, raw in enumerate(path.read_text(encoding="utf-8").splitlines(), 1):
        require("\t" in raw, f"{path}:{line_no}: malformed cap fragment row")
        encoded_id, limit = raw.split("\t", 1)
        parts = json.loads(encoded_id)
        cap = int(limit)
        require(
            isinstance(parts, list) and len(parts) == 1 and isinstance(parts[0], str)
            and GO_CASE_NAME.fullmatch(parts[0]) is not None
            and cap >= 1 and str(cap) == limit and encoded_id > previous,
            f"{path}:{line_no}: invalid, duplicate or out-of-order Go cap row",
        )
        caps[parts[0]] = cap
        previous = encoded_id
    require(bool(caps), f"{path}: empty cap fragment")
    return caps


def read_lean_entry_tests(path):
    entry = load(path)
    names = []
    for theorem in entry.get("theorems", ()):
        if theorem.get("test"):
            names.append(theorem["test"])
    for fault in entry.get("faults", ()):
        if fault.get("test"):
            names.append(fault["test"])
        if fault.get("valid_test"):
            names.append(fault["valid_test"])
    return entry["id"], sorted(set(names))


def source_bindings(workspace):
    observed = {path: digest(workspace / path) for path in SOURCE_DECLARATION_SHA256}
    require(observed == SOURCE_DECLARATION_SHA256,
            "An original source declaration, wrapper, checker or sandbox policy differs from the pinned source")
    return {"inputs": INPUT_BINDINGS, "source_declarations": observed}


def guard(root, workspace, name):
    observed = {}
    for key, arguments in (
        ("head", ("rev-parse", "HEAD")),
        ("tree", ("rev-parse", "HEAD^{tree}")),
        ("status", ("status", "--porcelain=v1", "--untracked-files=all")),
        ("patch", ("diff", "--binary", "HEAD")),
    ):
        result = subprocess.run(["git", *arguments], cwd=workspace, capture_output=True, check=False)
        (root / f"source-{name}.{key}").write_bytes(result.stdout)
        (root / f"source-{name}.{key}.stderr").write_bytes(result.stderr)
        observed[key] = {"exit": result.returncode, "sha256": digest(root / f"source-{name}.{key}")}
    valid = all(row["exit"] == 0 for row in observed.values())
    valid = valid and (root / f"source-{name}.head").read_text().strip() == SOURCE
    valid = valid and (root / f"source-{name}.tree").read_text().strip() == TREE
    valid = valid and not (root / f"source-{name}.status").read_bytes()
    valid = valid and not (root / f"source-{name}.patch").read_bytes()
    save(root / f"source-{name}.json", {"observed": observed, "clean_expected_source": valid})
    require(valid, f"Source identity or working files changed at {name}")


def source(root, workspace):
    root.mkdir(parents=True, exist_ok=True)
    for path, name in ((WORKFLOW, "recipe.yaml"), (HELPER, "proof.py")):
        shutil.copyfile(workspace / path, root / name)
    head = git(workspace, "rev-parse", "HEAD").decode().strip()
    parents = git(workspace, "show", "-s", "--format=%P", head).decode().split()
    head_tree = git(workspace, "rev-parse", head + "^{tree}").decode().strip()
    event = load(root / "push-event.json")
    identity = {
        "workflow_head": head, "workflow_tree": head_tree, "workflow_parents": parents,
        "source_sha": parents[0] if parents else None,
        "source_tree": git(workspace, "rev-parse", head + "^1^{tree}").decode().strip() if parents else None,
        "comparison_base": BASE,
    }
    save(root / "source-identity.json", identity)
    (root / "workflow-head.commit").write_bytes(git(workspace, "cat-file", "commit", head))
    (root / "head-status.txt").write_bytes(git(workspace, "status", "--porcelain=v1", "--untracked-files=all"))
    require(os.environ["GITHUB_EVENT_NAME"] == "push", "Only push events qualify")
    require(os.environ["GITHUB_RUN_ATTEMPT"] == "1", "A rerun of the hosted workflow does not qualify")
    require(os.environ["GITHUB_REF"] == event.get("ref") == "refs/heads/" + BRANCH,
            "The event does not name the isolated scratch branch")
    require(head == os.environ["GITHUB_SHA"] == os.environ["GITHUB_WORKFLOW_SHA"] == event.get("after")
            == event.get("head_commit", {}).get("id"), "Event, workflow and checkout heads differ")
    require(event.get("head_commit", {}).get("tree_id") == head_tree,
            "The push event tree differs from the checked workflow tree")
    require(event.get("repository", {}).get("full_name") == os.environ["GITHUB_REPOSITORY"],
            "The push event names another repository")
    require(os.environ["GITHUB_WORKFLOW_REF"] == os.environ["GITHUB_REPOSITORY"] + "/" + WORKFLOW + "@refs/heads/" + BRANCH,
            "The workflow reference is not the installed recipe on the scratch branch")
    require(parents == [SOURCE] and identity["source_tree"] == TREE,
            "The workflow must have exactly the pinned candidate as its sole parent")
    require(not (root / "head-status.txt").read_bytes(), "The workflow checkout is not clean")
    changes = git(workspace, "diff", "--name-status", "--no-renames", SOURCE, head).decode().splitlines()
    require(sorted(changes) == sorted(["A\t" + WORKFLOW, "A\t" + HELPER]),
            "The child must add only the two recipe paths")
    recipes = []
    for path, name in ((WORKFLOW, "recipe.yaml"), (HELPER, "proof.py")):
        entry = git(workspace, "ls-tree", head, "--", path).decode().strip()
        require(entry.startswith("100644 blob "), f"The recipe is not a regular 100644 blob: {path}")
        require(git(workspace, "show", head + ":" + path) == (root / name).read_bytes(),
                f"The retained recipe differs from the workflow commit: {path}")
        recipes.append({"path": path, "tree_entry": entry, "sha256": digest(root / name), "retained": name})
    save(root / "recipe-identities.json", recipes)
    (root / "source.commit").write_bytes(git(workspace, "cat-file", "commit", SOURCE))
    (root / "source-tree.txt").write_bytes(git(workspace, "ls-tree", "-r", "--full-tree", SOURCE))
    (root / "workflow-only.patch").write_bytes(git(workspace, "diff", "--binary", SOURCE, head))
    subprocess.run(["git", "checkout", "--detach", SOURCE], cwd=workspace, check=True)
    guard(root, workspace, "before-setup")
    save(root / "source-declaration-bindings.json", source_bindings(workspace))
    with (root / "source-mechanisms.tar").open("wb") as archive:
        subprocess.run(["git", "archive", "--format=tar", SOURCE, *MECHANISMS], cwd=workspace, stdout=archive, check=True)
    (root / "targets.txt").write_text("\n".join(TEST_LABELS) + "\n", encoding="utf-8")
    (root / "prebuild-targets.txt").write_text("\n".join(PREBUILD) + "\n", encoding="utf-8")
    save(root / "required-cases.json", STATIC_CASES)
    save(root / "case-caps.json", STATIC_CASE_CAPS)
    save(root / "consumer-declarations.json", DECLARATIONS)
    save(root / "support-labels.json", {
        "build_labels": list(BUILD_LABELS),
        "test_labels": list(TEST_LABELS),
        "expected_producers": EXPECTED_PRODUCERS,
        "expected_external_producers": {
            repo: {"mnemonic": mnemonic, "target": target}
            for repo, (mnemonic, target) in EXPECTED_EXTERNAL_PRODUCERS.items()
        },
        "target_completion_only": TARGET_COMPLETION_ONLY,
    })
    with Path(os.environ["GITHUB_ENV"]).open("a") as environment:
        environment.write(f"TESTED_SHA={SOURCE}\nLEGION_BASE_SHA={BASE}\n")
    (root / "setup-log.sh").write_text(
        'if [[ "${I7439_SETUP_LOG_ACTIVE:-}" != 1 ]]; then\n'
        '  export I7439_SETUP_LOG_ACTIVE=1\n'
        '  exec > >(tee -a "${PROOF_DIR:?}/setup-bazel.log") 2>&1\n'
        'fi\n', encoding="utf-8")
    print(f"Checked source {SOURCE}, tree {TREE}, sole parent of observed workflow {head}.")


def comparison(root, workspace):
    declarations = runpy.run_path(str(workspace / "bazel/stage-change-base.py"))["declarations"](workspace / "MODULE.bazel")
    snapshots = []
    for name, declaration in declarations.items():
        path = root / "change-base" / (name + ".tar")
        with tarfile.open(path) as archive:
            manifest = json.load(archive.extractfile("snapshot.json"))
        require(manifest == {"commit": BASE, **declaration}, f"Wrong comparison-base snapshot: {name}")
        snapshots.append({"repository": name, "path": path.relative_to(root).as_posix(),
                          "sha256": digest(path), "manifest": manifest})
    save(root / "comparison-base-trace.json", {
        "source_sha": SOURCE,
        "comparison_base": BASE,
        "source_reference_trace_sha256": digest(root / "comparison-base-source-trace.txt"),
        "snapshots": snapshots,
        "boundary": "All MODULE change_base snapshots are staged once before repository resolution without issuing a second Bazel graph query.",
    })
    print(f"Retained comparison-base trace for {len(snapshots)} staged snapshots.")


def resources(root, workspace):
    guard(root, workspace, "after-setup")
    shutil.copyfile(Path.home() / ".bazelrc", root / "setup.bazelrc")
    meminfo = Path("/proc/meminfo").read_text()
    cgroup = Path("/proc/self/cgroup").read_text()
    (root / "runner-meminfo.txt").write_text(meminfo)
    (root / "runner-cgroup.txt").write_text(cgroup)
    affinity = sorted(os.sched_getaffinity(0))
    memory = int(next(line.split()[1] for line in meminfo.splitlines() if line.startswith("MemTotal:"))) * 1024
    cpus = len(affinity)
    limits = []
    for line in cgroup.splitlines():
        if not line.startswith("0::"):
            continue
        relative = PurePosixPath(line[3:])
        require(".." not in relative.parts, "The runner's cgroup path leaves the cgroup mount")
        directory = Path("/sys/fs/cgroup") / str(relative).lstrip("/")
        while True:
            row = {"path": str(directory)}
            for name in ("cpu.max", "memory.max"):
                path = directory / name
                if path.is_file():
                    row[name] = path.read_text().strip()
            if "cpu.max" in row:
                quota, period = row["cpu.max"].split()
                if quota != "max":
                    cpus = min(cpus, math.floor(int(quota) / int(period)))
            if row.get("memory.max", "max") != "max":
                memory = min(memory, int(row["memory.max"]))
            limits.append(row)
            if directory == Path("/sys/fs/cgroup"):
                break
            directory = directory.parent
    memory_mb = memory // (2 * 1024 * 1024)
    checked_producers = []
    declarations_match = True
    for mnemonic, relative, cpu_req, mem_req, snippets in PRODUCER_DECLARATIONS:
        source_path = workspace / relative
        source_text = source_path.read_text(encoding="utf-8")
        matched = all(snippet in source_text for snippet in snippets)
        declarations_match = declarations_match and matched
        checked_producers.append({
            "mnemonic": mnemonic,
            "path": relative,
            "sha256": digest(source_path),
            "cpu": cpu_req,
            "memory_mb": mem_req,
            "matched": matched,
        })
    budget_ok = cpus >= MINIMUM_CPU and memory_mb >= MINIMUM_MEMORY_MB
    save(root / "runner-resources.json", {
        "runner_os": os.environ.get("RUNNER_OS"),
        "runner_arch": os.environ.get("RUNNER_ARCH"),
        "runner_name": os.environ.get("RUNNER_NAME"),
        "cpu_affinity": affinity,
        "cgroup_limits": limits,
        "available_memory_bytes": memory,
        "bazel_jobs": cpus,
        "bazel_cpu": cpus,
        "bazel_memory_mb": memory_mb,
        "memory_fraction": "1/2",
        "local_test_jobs": 1,
        "minimum_cpu": MINIMUM_CPU,
        "minimum_memory_mb": MINIMUM_MEMORY_MB,
        "producer_declarations": checked_producers,
        "producer_declarations_match": declarations_match,
        "budget_satisfies_reservations": budget_ok,
    })
    require(declarations_match, "An original isolated producer action no longer matches its source block-network or resource declaration")
    require(budget_ok,
            f"Runner budget {cpus} CPU / {memory_mb} MiB cannot satisfy isolated producer reservations {MINIMUM_CPU} CPU / {MINIMUM_MEMORY_MB} MiB")
    with Path(os.environ["GITHUB_ENV"]).open("a") as environment:
        environment.write(f"BAZEL_CPUS={cpus}\nBAZEL_MEMORY_MB={memory_mb}\n")
    print(f"Runner budget: {cpus} CPU(s), {memory_mb} MiB for Bazel; producer reservations require at least {MINIMUM_CPU} CPU / {MINIMUM_MEMORY_MB} MiB; one test at a time.")


def record(root, workspace, phase):
    out = root / phase
    out.mkdir(parents=True, exist_ok=True)
    environment = dict(os.environ, BEP_DIR=str(out))
    run_id = "/".join(os.environ[key] for key in ("GITHUB_REPOSITORY", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "GITHUB_JOB"))
    result = subprocess.run([
        "bash", str(workspace / ".github/scripts/ci-build-and-test.sh"), "record", "github-actions", run_id + "/" + phase,
    ], cwd=workspace, env=environment, check=False)
    (out / "result-reader.exit").write_text(str(result.returncode) + "\n")
    state = Path(os.environ["RUNNER_TEMP"]) / "ci-build-and-test"
    if state.is_dir():
        destination = out / "bazel-state"
        destination.mkdir(exist_ok=True)
        for path in state.iterdir():
            if path.is_file():
                shutil.copyfile(path, destination / path.name)
    before = Path(os.environ["RUNNER_TEMP"]) / "oom-kills-before"
    if before.is_file():
        shutil.copyfile(before, out / "oom-kills-before")
        with (out / "oom-kills.json").open("wb") as report:
            subprocess.run(["bash", str(workspace / ".github/scripts/ci-oom-kills.sh"), str(before)],
                           cwd=workspace, stdout=report, check=False)
    return result.returncode


def collect(root, workspace, phase=None):
    errors, outputs, copied, xml_index, actions, configurations = [], [], {}, {}, [], {}
    configured, completed, results, summaries = [], [], [], []
    target_roots = {}
    if phase != "prebuild":
        retained = root / "prebuild-collection.json"
        if retained.is_file():
            prebuild = load(retained)
            errors.extend(prebuild["errors"])
            outputs.extend(prebuild["outputs"])
            copied.update((row["path"], row) for row in prebuild["manifest"])
            actions.extend(prebuild["actions"])
            configurations.update(prebuild.get("configurations", {}))
            configured.extend(prebuild["configured"])
            completed.extend(prebuild["completed"])
            results.extend(prebuild["results"])
            summaries.extend(prebuild["summaries"])
        else:
            errors.append("Missing immediate prebuild artifact collection")

    def copy_once(source_path, destination):
        source_path = source_path.resolve()
        key = str(destination.relative_to(root))
        if key in copied:
            require(copied[key]["source"] == str(source_path), f"Two sources claim artifact {key}")
            return copied[key]
        destination.parent.mkdir(parents=True, exist_ok=True)
        with source_path.open("rb") as incoming, destination.open("xb") as outgoing:
            shutil.copyfileobj(incoming, outgoing)
        row = {"source": str(source_path), "path": key, "sha256": digest(destination), "bytes": destination.stat().st_size}
        copied[key] = row
        return row

    logs_file = root / "testlogs-path"
    if phase != "prebuild" and logs_file.is_file():
        base = Path(logs_file.read_text().strip())
        for target in TEST_LABELS:
            directory = (base / target[2:].replace(":", "/")).resolve()
            target_roots[target] = directory
            if not directory.is_dir():
                continue
            for parent, directories, files in os.walk(directory, followlinks=False):
                for name in directories:
                    if (Path(parent) / name).is_symlink():
                        errors.append(f"Uncollected directory symlink in exact testlogs: {Path(parent) / name}")
                for name in files:
                    path = Path(parent) / name
                    try:
                        require(path.resolve().is_relative_to(directory), f"Artifact leaves exact testlogs: {path}")
                        copy_once(path, root / "test/testlogs" / target[2:].replace(":", "/") / path.relative_to(directory))
                    except (OSError, ValueError) as error:
                        errors.append(str(error))
    for current in (("prebuild",) if phase == "prebuild" else ("test",)):
        bep = root / current / "bep.json"
        if not bep.is_file():
            bep = root / current / "build.json"
        if not bep.is_file():
            errors.append(f"Missing {current} BEP")
            continue
        with bep.open(encoding="utf-8") as stream:
            for number, line in enumerate(stream, 1):
                try:
                    event = json.loads(line)
                    config_id = event.get("id", {}).get("configuration", {}).get("id")
                    if config_id and "configuration" in event:
                        configurations[f"{current}:{config_id}"] = {
                            "phase": current, "id": config_id, "configuration": event["configuration"],
                        }
                    configured_id = event.get("id", {}).get("targetConfigured")
                    if configured_id:
                        configured.append({"phase": current, "label": label(configured_id.get("label", "")),
                                           "identity": configured_id, "configured": event.get("configured", {})})
                    completed_id = event.get("id", {}).get("targetCompleted")
                    if completed_id:
                        completed.append({"phase": current, "label": label(completed_id.get("label", "")),
                                          "identity": completed_id, "completed": event.get("completed", {})})
                    summary_id = event.get("id", {}).get("testSummary")
                    if summary_id:
                        summaries.append({"phase": current, "label": label(summary_id.get("label", "")),
                                          "identity": summary_id, "summary": event.get("testSummary", {})})
                    action = event.get("action", {})
                    action_id = event.get("id", {}).get("actionCompleted")
                    owner_raw = (action_id or {}).get("label") or action.get("label", "")
                    owner = label(owner_raw)
                    mnemonic = action.get("type")
                    is_producer = mnemonic in PRODUCER_MNEMONICS
                    if action and is_producer:
                        actions.append({
                            "phase": current,
                            "label": owner,
                            "mnemonic": mnemonic,
                            "id": event.get("id"),
                            "action": action,
                        })
                        for name in ("stdout", "stderr"):
                            output = action.get(name, {})
                            uri = output.get("uri")
                            if not uri:
                                continue
                            try:
                                location = urlsplit(uri)
                                require(location.scheme == "file" and not location.netloc,
                                        f"Expected a local producer action log, received {uri!r}")
                                path = Path(unquote(location.path))
                                row = copy_once(path, root / current / "producer-logs" / hashlib.sha256(uri.encode()).hexdigest() / name)
                                outputs.append({**row, "phase": current, "label": owner, "mnemonic": mnemonic, "uri": uri, "name": name})
                            except (OSError, ValueError) as error:
                                errors.append(f"{current} {owner} {name}: {error}")
                    result_id = event.get("id", {}).get("testResult")
                    if not result_id:
                        continue
                    target = label(result_id.get("label", ""))
                    results.append({"phase": current, "label": target, "identity": result_id,
                                    "result": event.get("testResult", {})})
                    for output in event.get("testResult", {}).get("testActionOutput", []):
                        uri = output.get("uri", "")
                        location = urlsplit(uri)
                        require(location.scheme == "file" and not location.netloc,
                                f"Expected a local executed artifact, received {uri!r}")
                        path = Path(unquote(location.path)).resolve()
                        directory = target_roots.get(target)
                        require(directory is not None and path.is_relative_to(directory) and path.is_file(),
                                f"Artifact unavailable beneath {target}'s exact testlogs: {uri}")
                        row = copy_once(path, root / "test/testlogs" / target[2:].replace(":", "/") / path.relative_to(directory))
                        outputs.append({**row, "phase": current, "label": target, "identity": result_id,
                                        "uri": uri, "name": output.get("name")})
                        if output.get("name") == "test.xml":
                            require(uri not in xml_index or xml_index[uri] == row["path"], "Ambiguous XML URI")
                            xml_index[uri] = row["path"]
                except (OSError, ValueError, TypeError, AttributeError) as error:
                    errors.append(f"{current} BEP line {number}: {error}")
    if phase == "prebuild":
        save(root / "prebuild-collection.json", {
            "errors": errors, "outputs": outputs, "manifest": list(copied.values()),
            "actions": actions, "configurations": configurations, "configured": configured,
            "completed": completed, "results": results, "summaries": summaries,
        })
        (root / "prebuild/collection.exit").write_text(str(int(bool(errors))) + "\n")
        for error in errors:
            print(error, file=sys.stderr)
        print(f"Immediately retained {len(copied)} available prebuild producer logs and {len(actions)} producer action events.")
        return int(bool(errors))
    (root / "test").mkdir(exist_ok=True)
    save(root / "test/test-xml-index.json", {uri: str(Path(path).relative_to("test")) for uri, path in xml_index.items()})
    save(root / "collected-outputs.json", outputs)
    save(root / "artifact-manifest.json", sorted(copied.values(), key=lambda row: row["path"]))
    save(root / "producer-actions.json", actions)
    save(root / "action-configurations.json", configurations)
    save(root / "configured-test-targets.json", configured)
    save(root / "completed-targets.json", completed)
    save(root / "raw-test-results.json", results)
    save(root / "raw-test-summaries.json", summaries)
    save(root / "collection-errors.json", errors)
    try:
        guard(root, workspace, "after-test")
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        errors.append(str(error))
        save(root / "collection-errors.json", errors)
    for error in errors:
        print(error, file=sys.stderr)
    print(f"Retained {len(copied)} raw files and {len(outputs)} advertised outputs from {len(TEST_LABELS)} exact testlog directories.")
    return int(bool(errors))


def find_casecap_records(root, directory, target):
    case_records = {}
    for path in directory.rglob("go-*.jsonl"):
        if path.parent.name == "casecap":
            name = "casecap/" + path.name
            require(name not in case_records, f"Repeated raw public-wrapper case-cap record for {target}")
            case_records[name] = (path.relative_to(root).as_posix(), path.read_bytes())
    for path in directory.rglob("outputs.zip"):
        with zipfile.ZipFile(path) as archive:
            names = archive.namelist()
            require(len(names) == len(set(names)), f"Repeated undeclared-output ZIP member for {target}")
            for name in names:
                member = PurePosixPath(name)
                if member.parent.as_posix() == "casecap" and member.match("go-*.jsonl"):
                    data = archive.read(name)
                    if name in case_records:
                        require(case_records[name][1] == data, "The ZIP and raw Go record differ")
                    else:
                        case_records[name] = (path.relative_to(root).as_posix() + ":" + name, data)
    require(len(case_records) == 1, f"{target} lacks a unique public-wrapper Go case-cap record")
    return next(iter(case_records.values()))


def find_forced_order_events(root, shard_dir, target, shard):
    event_files = {}
    for path in sorted(shard_dir.rglob("*.jsonl")):
        if path.parent.name == "test.outputs":
            name = path.name
            require(name not in event_files, f"Repeated raw forced-order event file for {target} shard {shard}: {name}")
            event_files[name] = (path.relative_to(root).as_posix(), path.read_bytes())
    for path in sorted(shard_dir.rglob("outputs.zip")):
        with zipfile.ZipFile(path) as archive:
            names = archive.namelist()
            require(len(names) == len(set(names)), f"Repeated undeclared-output ZIP member for {target} shard {shard}")
            for name in names:
                member = PurePosixPath(name)
                if member.parent.as_posix() == "." and member.suffix == ".jsonl":
                    data = archive.read(name)
                    if name in event_files:
                        require(event_files[name][1] == data,
                                f"ZIP and raw forced-order event file differ for {target} shard {shard}: {name}")
                    else:
                        event_files[name] = (path.relative_to(root).as_posix() + ":" + name, data)
    require(bool(event_files), f"{target} shard {shard} lacks retained forced-order test2json .jsonl outputs")
    return event_files


def qualify_producers(actions, configurations, outputs):
    require(all(row["phase"] == "prebuild" for row in actions),
            "An isolated producer action executed during the test phase")
    seen_main = {}
    seen_external = {}
    seen_actions = set()
    for row in actions:
        mnemonic = row.get("action", {}).get("type")
        require(row.get("mnemonic") == mnemonic, "Retained producer mnemonic differs from its original BEP action type")
        owner = row["label"]
        action = row["action"]
        action_id = row.get("id", {}).get("actionCompleted", {})
        require(label(action_id.get("label") or action.get("label", "")) == owner,
                f"Retained producer owner differs from its original BEP action: {owner}")
        config_id = row.get("id", {}).get("actionCompleted", {}).get("configuration", {}).get("id")
        require(action.get("success") is True and action.get("exitCode", 0) == 0 and bool(config_id),
                f"Producer action failed or lacks configuration: {owner} ({mnemonic})")
        require(f"prebuild:{config_id}" in configurations,
                f"Producer action configuration was not retained from prebuild BEP: {owner} ({config_id})")
        action_key = (owner, mnemonic, config_id, action_id.get("primaryOutput", ""))
        require(action_key not in seen_actions, f"Duplicate prebuild producer action identity: {action_key}")
        seen_actions.add(action_key)
        if owner in EXPECTED_PRODUCERS:
            expected = EXPECTED_PRODUCERS[owner]
            require(mnemonic == expected,
                    f"Wrong producer mnemonic for {owner}: expected {expected}, received {mnemonic}")
            seen_main[owner] = mnemonic
        else:
            ext = external_repo_key(owner)
            require(ext is not None and ext[0] in EXPECTED_EXTERNAL_PRODUCERS,
                    f"Unexpected producer owner or mnemonic: {owner} ({mnemonic})")
            expected_mnemonic, target_suffix = EXPECTED_EXTERNAL_PRODUCERS[ext[0]]
            require(mnemonic == expected_mnemonic and ext[1] == "//" + target_suffix,
                    f"Wrong external producer mnemonic or target for {owner}: expected {expected_mnemonic}/{target_suffix}, received {mnemonic}")
            seen_external[ext[0]] = owner
        for name in ("stdout", "stderr"):
            uri = action.get(name, {}).get("uri")
            if uri:
                require(any(item["phase"] == "prebuild" and item["label"] == owner
                            and item["name"] == name and item["uri"] == uri for item in outputs),
                        f"Missing immediately retained producer {name}: {owner}")
    missing_main = sorted(set(EXPECTED_PRODUCERS) - set(seen_main))
    require(not missing_main, f"Missing expected prebuild producer actions: {missing_main}")
    missing_ext = sorted(set(EXPECTED_EXTERNAL_PRODUCERS) - set(seen_external))
    require(not missing_ext, f"Missing expected prebuild ExtractGoModuleProxy actions: {missing_ext}")
    return {"main_producers": seen_main, "external_producers": seen_external}


def require_producer_strategies(recipe):
    expected = sorted("--strategy=" + mnemonic + "=linux-sandbox" for mnemonic in PRODUCER_MNEMONICS)
    for command in ("build", "test"):
        marker = "          ci_bazel_run " + command + " --config=ci \\\n"
        sections = recipe.split(marker)
        require(len(sections) == 2, f"Missing unique {command} invocation with strict producer strategies")
        invocation = sections[1].split("          statuses=", 1)[0]
        observed = re.findall(r"--strategy=[^\s\\]+", invocation)
        require(sorted(observed) == expected,
                f"The {command} invocation lacks exact strict linux-sandbox strategies for all producer mnemonics")


def qualify_go_case_cap(root, workspace, reader, target, declaration, attempt, reports):
    xml = reports["test.xml"]
    with xml.open("rb") as report:
        tree = reader.ET.parse(report, parser=reader.ET.XMLParser(target=reader.ReportTree())).getroot()
    require(tree.tag == "testsuites", f"{target} XML is not a rules_go testsuites report")
    xml_cases = list(tree.iter("testcase"))
    require(xml_cases and all(not any(child.tag in reader.CASE_TAGS for child in node) for node in xml_cases),
            f"{target} has a skipped, failing or flaky XML case")
    xml_names = [node.get("name", "") for node in xml_cases]
    require(len(xml_names) == len(set(xml_names)), f"{target} XML contains repeated case names")
    xml_top_levels = {node.get("name", "").split("/", 1)[0] for node in xml_cases}
    require(all(GO_CASE_NAME.fullmatch(name) is not None for name in xml_top_levels),
            f"{target} XML has an invalid Go top-level case name")
    fragment = declaration["case_caps_fragment"]
    caps = read_cap_fragment(workspace / fragment) if fragment else {}
    if declaration["kind"] == "go_case_cap_static":
        expected = declaration["static_cases"]
        require(xml_top_levels == set(expected),
                f"{target} reports an unexpected top-level case or subcase parent")
        environment = dict(os.environ, GO_TEST_WRAP_TESTV="1", TEST_TARGET=target, XML_OUTPUT_FILE=str(xml))
        subprocess.run([
            "bash", str(workspace / "bazel/go/required-cases-check.sh"), "--name", "i7439-isolated-producers",
            "--cases", str(root / "required-cases.json"), "--", str(reports["test.log"]),
        ], cwd=workspace, env=environment, check=True)
    else:
        run_regex = re.compile(declaration["run_pattern"]) if declaration["run_pattern"] else None
        skip_regex = re.compile(declaration["skip_pattern"]) if declaration["skip_pattern"] else None
        for name in xml_top_levels:
            if run_regex is not None:
                require(run_regex.search(name) is not None, f"{target} ran case outside original -test.run filter: {name}")
            if skip_regex is not None:
                require(skip_regex.search(name) is None, f"{target} ran case excluded by original -test.skip filter: {name}")
    directory = root / "test/testlogs" / target[2:].replace(":", "/")
    case_path, data = find_casecap_records(root, directory, target)
    rows = [json.loads(line) for line in data.decode("utf-8").splitlines()]
    require(rows and rows[-1] == {"complete": True}, f"{target} has no complete framed case-cap footer")
    seen, observed_cases = set(), []
    for row in rows[:-1]:
        require(isinstance(row, dict) and {"case", "status", "seconds"} <= row.keys()
                and row.keys() <= {"case", "status", "seconds", "wait"}, f"Malformed framed case-cap row for {target}")
        case = row["case"]
        require(isinstance(case, str) and GO_CASE_NAME.fullmatch(case) is not None
                and case not in seen and row["status"] == "pass",
                f"{target} has a repeated, unexpected, skipped or failing framed top-level case")
        require(case in xml_top_levels, f"{target} framed record names a case absent from XML: {case}")
        seen.add(case)
        seconds, wait = row["seconds"], row.get("wait", 0)
        cap = declaration["static_cases"][case] if declaration["kind"] == "go_case_cap_static" else caps.get(case, 60)
        require(type(seconds) in (int, float) and math.isfinite(seconds) and seconds >= 0
                and type(wait) in (int, float) and math.isfinite(wait) and 0 <= wait <= seconds
                and seconds - wait <= cap, f"The original {cap}s cap was not satisfied for {target}: {case}")
        observed_cases.append({"case": case, "cap_seconds": cap, "seconds": seconds, "wait": wait})
    if declaration["kind"] == "go_case_cap_static":
        expected_set = set(declaration["static_cases"])
        require(seen == expected_set, f"{target} lacks original framed top-level cases: {sorted(expected_set - seen)}")
    else:
        require(bool(seen) and seen == xml_top_levels,
                f"{target} framed case-cap record does not match executed top-level XML cases")
    return {"cases": observed_cases, "case_record": case_path}


def qualify_lean_entry(workspace, target, declaration, reports):
    log_text = reports["test.log"].read_text(encoding="utf-8")
    lines = log_text.splitlines()
    entry_id, expected_tests = read_lean_entry_tests(workspace / declaration["entry_file"])
    summary_line = f"{len(expected_tests)} of the {len(expected_tests)} tests entry {entry_id} names passed"
    require(summary_line in lines,
            f"{target} missing native leancores verdict summary: {summary_line!r}")
    for package in declaration["entry_packages"]:
        require(f"=== {package}" in lines, f"{target} missing native package header for {package}")
    limit = declaration["deadline_seconds"][0]
    elapsed_matches = [
        int(match.group(1))
        for line in lines
        if (match := re.fullmatch(rf"([0-9]+) s from the first check to the last, limit {limit} s", line))
    ]
    require(len(elapsed_matches) == 1 and elapsed_matches[0] <= limit,
            f"{target} missing native entry elapsed-time verdict within {limit}s")
    require(not any(line.startswith(("FAIL:", "UNKNOWN:")) for line in lines),
            f"{target} native Lean log contains FAIL/UNKNOWN")
    native_bad = re.compile(r"(?m)^\s*--- (?:SKIP|FAIL):")
    require(native_bad.search(log_text) is None,
            f"{target} native Lean output contains a skipped or failing child test")
    return {
        "entry_id": entry_id,
        "verdict_line": summary_line,
        "named_tests_count": len(expected_tests),
        "elapsed_seconds": elapsed_matches[0],
        "evidence_limit": declaration["evidence_limit"],
    }


def qualify_lean_fixed_seed(target, declaration, reports):
    log_text = reports["test.log"].read_text(encoding="utf-8")
    lines = log_text.splitlines()
    spec = declaration["fixed_seed"]
    expected_base = spec["base"]
    expected_count = spec["count"]
    expected_last = expected_base + expected_count - 1
    expected_control = (
        f"control: the planted difference at seed {expected_base} was reported "
        f"({spec['test']}, LEANCOMPARE_PLANT=1)"
    )
    require(expected_control in lines,
            f"{target} missing native planted-difference control confirmation")
    require(f"leancopy seeds: first={expected_base} count={expected_count}" in log_text,
            f"{target} missing native fixed-seed count line")
    compare_matches = [match for line in lines if (match := LEAN_COMPARE_LINE.fullmatch(line))]
    require(len(compare_matches) == 1, f"{target} missing unique native leancompare summary line")
    fields = compare_matches[0].groupdict()
    require(
        fields["target"] == target.split(":", 1)[1]
        and int(fields["seeds"]) == expected_count
        and int(fields["differences"]) == 0
        and int(fields["first"]) == expected_base
        and int(fields["last"]) == expected_last,
        f"{target} native leancompare summary does not match fixed-seed contract: {fields}",
    )
    require(int(fields["seconds"]) <= declaration["deadline_seconds"][0],
            f"{target} native fixed-seed comparison exceeded its original deadline")
    require(not any(line.startswith(("FAIL:", "UNKNOWN:")) for line in lines),
            f"{target} native Lean fixed-seed log contains FAIL/UNKNOWN")
    require(re.search(r"(?m)^\s*--- (?:SKIP|FAIL):", log_text) is None,
            f"{target} native Lean comparison contains a skipped or failing child test")
    return {
        "first_seed": expected_base,
        "last_seed": expected_last,
        "seeds": expected_count,
        "differences": 0,
        "planted_control": expected_control,
        "evidence_limit": declaration["evidence_limit"],
    }


def qualify_forced_order_shard(root, target, declaration, shard, reports):
    shard_dir = reports["test.xml"].parent
    event_files = find_forced_order_events(root, shard_dir, target, shard)
    expected_pkg = declaration["package_import"]
    passed_cases = {}
    for filename, (retained_path, raw) in sorted(event_files.items()):
        case_prefix = filename.split(".", 1)[0]
        require(FORCED_ORDER_CASE_NAME.fullmatch(case_prefix) is not None,
                f"{target} shard {shard} has unexpected test2json event filename: {filename}")
        events = [json.loads(line) for line in raw.decode("utf-8").splitlines() if line.strip()]
        require(bool(events), f"{target} shard {shard} has empty test2json events: {filename}")
        require(all(ev.get("Package") == expected_pkg for ev in events if ev.get("Package")),
                f"{target} shard {shard} event package mismatch in {filename}")
        bad = [ev for ev in events if ev.get("Action") in ("fail", "skip")]
        require(not bad, f"{target} shard {shard} has skipped or failing test2json event in {filename}")
        case_pass = [ev for ev in events if ev.get("Test") == case_prefix and ev.get("Action") == "pass"]
        require(len(case_pass) == 1, f"{target} shard {shard} lacks passing test2json event for {case_prefix}")
        require(case_prefix not in passed_cases, f"{target} shard {shard} repeated case {case_prefix}")
        passed_cases[case_prefix] = retained_path
    log_text = reports["test.log"].read_text(encoding="utf-8")
    require(f"ok {expected_pkg}" in log_text and f"FAIL {expected_pkg}" not in log_text,
            f"{target} shard {shard} log lacks passing forced-order-run.sh confirmation")
    require(log_text.splitlines().count(f"ok {expected_pkg}") == len(passed_cases),
            f"{target} shard {shard} is missing a native test2json output for an executed child")
    return {
        "shard": shard,
        "cases": sorted(passed_cases),
        "event_files": passed_cases,
    }


def qualify(root, workspace):
    save(root / "qualification-status.json", {
        "qualified": False,
        "reason": "Qualification incomplete; failed, missing, interrupted or timed-out phases do not qualify.",
    })
    guard(root, workspace, "before-qualification")
    require_producer_strategies((root / "recipe.yaml").read_text(encoding="utf-8"))
    require(load(root / "source-declaration-bindings.json") == source_bindings(workspace),
            "Original source and retained inventory bindings changed")
    identity = load(root / "source-identity.json")
    event = load(root / "push-event.json")
    run = load(root / "run-identity.json")
    require(identity["source_sha"] == SOURCE and identity["source_tree"] == TREE
            and identity["workflow_parents"] == [SOURCE] and identity["comparison_base"] == BASE,
            "The source identity differs from the pinned candidate")
    require(identity["workflow_head"] == event["after"] == event["head_commit"]["id"]
            == run["push_head"] == run["workflow_sha"] == os.environ["GITHUB_SHA"], "Workflow head identities differ")
    require(identity["workflow_tree"] == event["head_commit"]["tree_id"], "Workflow tree identities differ")
    require(event["ref"] == run["ref"] == "refs/heads/" + BRANCH and run["event"] == "push", "The event is not the scratch push")
    require(run["attempt"] == os.environ["GITHUB_RUN_ATTEMPT"] == "1", "A hosted workflow rerun does not qualify")
    require(load(root / "required-cases.json") == STATIC_CASES, "The static required-case declaration changed")
    require(load(root / "case-caps.json") == STATIC_CASE_CAPS, "The static case-cap map changed")
    require(load(root / "consumer-declarations.json") == DECLARATIONS, "The original wrapper declarations changed")
    require(load(root / "support-labels.json") == {
        "build_labels": list(BUILD_LABELS),
        "test_labels": list(TEST_LABELS),
        "expected_producers": EXPECTED_PRODUCERS,
        "expected_external_producers": {
            repo: {"mnemonic": mnemonic, "target": target}
            for repo, (mnemonic, target) in EXPECTED_EXTERNAL_PRODUCERS.items()
        },
        "target_completion_only": TARGET_COMPLETION_ONLY,
    }, "The build-label or producer declarations changed")
    require((root / "targets.txt").read_text().splitlines() == list(TEST_LABELS), "The selected test labels changed")
    require((root / "prebuild-targets.txt").read_text().splitlines() == PREBUILD, "The single prebuild target list changed")
    require((Path.home() / ".bazelrc").read_bytes() == (root / "setup.bazelrc").read_bytes(),
            "The checked source's installed Bazel configuration changed")
    resources_data = load(root / "runner-resources.json")
    expected_producer_rows = [
        {"mnemonic": mnemonic, "path": relative, "sha256": digest(workspace / relative),
         "cpu": cpu_req, "memory_mb": mem_req, "matched": True}
        for mnemonic, relative, cpu_req, mem_req, _ in PRODUCER_DECLARATIONS
    ]
    require(resources_data.get("budget_satisfies_reservations") is True
            and resources_data.get("bazel_cpu", 0) >= MINIMUM_CPU
            and resources_data.get("bazel_memory_mb", 0) >= MINIMUM_MEMORY_MB
            and resources_data.get("minimum_cpu") == MINIMUM_CPU
            and resources_data.get("minimum_memory_mb") == MINIMUM_MEMORY_MB
            and resources_data.get("producer_declarations_match") is True
            and resources_data.get("producer_declarations") == expected_producer_rows
            and resources_data.get("local_test_jobs") == 1,
            "Runner resources or original producer declarations do not satisfy unchanged reservations")
    require(load(root / "collection-errors.json") == [], "Raw artifact collection recorded errors")
    require((root / "comparison-base.exit").read_text().strip() == "0", "Comparison-base staging or tracing failed")
    base_trace = load(root / "comparison-base-trace.json")
    require(base_trace.get("source_sha") == SOURCE and base_trace.get("comparison_base") == BASE
            and base_trace.get("source_reference_trace_sha256") == digest(root / "comparison-base-source-trace.txt"),
            "The comparison-base trace changed")
    for snapshot in base_trace["snapshots"]:
        require(digest(root / snapshot["path"]) == snapshot["sha256"]
                and snapshot["manifest"]["commit"] == BASE, "A staged comparison-base snapshot changed")
    for name in ("collection.exit", "result-reader-tee.exit", "collection-tee.exit"):
        require((root / "prebuild" / name).read_text().strip() == "0", "Immediate prebuild log retention failed")
    for name in ("before-setup", "after-setup", "before-prebuild", "before-test", "after-test"):
        require(load(root / f"source-{name}.json")["clean_expected_source"] is True, f"Missing clean source guard: {name}")
        require((root / f"source-{name}.head").read_text().strip() == SOURCE
                and (root / f"source-{name}.tree").read_text().strip() == TREE
                and not (root / f"source-{name}.status").read_bytes()
                and not (root / f"source-{name}.patch").read_bytes(), f"Source changed at {name}")
    recipes = load(root / "recipe-identities.json")
    require(len(recipes) == 2 and {(row["path"], row["retained"]) for row in recipes}
            == {(WORKFLOW, "recipe.yaml"), (HELPER, "proof.py")}, "Missing or repeated recipe identity")
    for recipe in recipes:
        path = root / recipe["retained"]
        require(digest(path) == recipe["sha256"] and path.read_bytes()
                == git(workspace, "show", identity["workflow_head"] + ":" + recipe["path"]), "Recipe identity changed")
    run_id = "/".join(os.environ[key] for key in ("GITHUB_REPOSITORY", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "GITHUB_JOB"))
    records = {}
    for phase, command in (("prebuild", "build"), ("test", "test")):
        out = root / phase
        record_data = load(out / "ci-failed-targets.json")
        require(record_data.get("version") == 1 and record_data.get("producer") == "github-actions"
                and record_data.get("run_id") == run_id + "/" + phase, f"Wrong {phase} result producer or run")
        require(record_data.get("head_sha") == SOURCE == os.environ["TESTED_SHA"]
                and record_data.get("base_sha") == BASE, f"Wrong {phase} source")
        require(record_data.get("command") == command and record_data.get("termination") == "exited"
                and record_data.get("exit_code") == 0 and record_data.get("event_file") == "complete",
                f"{phase} did not finish successfully with a complete BEP; timeout or interruption is unqualified")
        require(not record_data.get("failed_targets") and not record_data.get("unjudged_targets"),
                f"{phase} has failed or unjudged targets")
        for path in (out / "phase.exit", out / "process.exit", out / "log-tee.exit", out / "result-reader.exit",
                     out / f"bazel-state/{command}.exit"):
            require(path.read_text().strip() == "0", f"Nonzero independent exit: {path}")
        for path in (out / "bazel.log", out / f"{command}-exec.binpb.zst"):
            require(path.is_file() and path.stat().st_size > 0, f"Missing full process log or execution log: {path}")
        records[phase] = record_data

    actions = load(root / "producer-actions.json")
    configurations = load(root / "action-configurations.json")
    outputs = load(root / "collected-outputs.json")
    producer_summary = qualify_producers(actions, configurations, outputs)

    completed = load(root / "completed-targets.json")
    for target in PREBUILD:
        rows = [row for row in completed if row["phase"] == "prebuild" and row["label"] == target
                and not row["identity"].get("aspect")]
        require(len(rows) == 1 and rows[0]["completed"].get("success") is True
                and rows[0]["identity"].get("configuration", {}).get("id"),
                f"Missing unique successful configured prebuild completion: {target}")
    configured = load(root / "configured-test-targets.json")
    for target, declaration in DECLARATIONS.items():
        for phase in ("prebuild", "test"):
            rows = [row for row in configured if row["phase"] == phase and row["label"] == target]
            require(len(rows) == 1, f"The {phase} BEP does not configure exactly one original public target: {target}")
            require(set(rows[0]["configured"].get("tag", [])) == set(declaration["tags"]),
                    f"The configured {phase} target changed its original tags, resources or deadline: {target}")
            require(rows[0]["configured"].get("testSize") == declaration["size"].upper(),
                    f"The configured {phase} test size changed: {target}")

    raw_results = load(root / "raw-test-results.json")
    raw_by_coord = {}
    for row in raw_results:
        require(row["phase"] == "test", "Unexpected testResult outside test phase")
        coordinate = row["identity"]
        key = (row["label"], coordinate.get("run"), coordinate.get("shard"), coordinate.get("attempt"))
        require(key not in raw_by_coord, f"Repeated raw test attempt coordinate: {key}")
        raw_by_coord[key] = row
        result = row["result"]
        require(coordinate.get("configuration", {}).get("id")
                and result.get("status") == "PASSED" and not result.get("cachedLocally")
                and not result.get("executionInfo", {}).get("cachedRemotely")
                and result.get("executionInfo", {}).get("strategy") == "linux-sandbox"
                and result.get("executionInfo", {}).get("exitCode", 0) == 0,
                f"{key} lacks a complete, uncached first passing linux-sandbox attempt")
    require(set(raw_by_coord) == EXPECTED_SHARD_COORDINATES,
            f"Raw BEP shard coordinates differ from expected 17 shards: missing={sorted(EXPECTED_SHARD_COORDINATES - set(raw_by_coord))}, extra={sorted(set(raw_by_coord) - EXPECTED_SHARD_COORDINATES)}")

    raw_summaries = load(root / "raw-test-summaries.json")
    require(len(raw_summaries) == len(TEST_LABELS) and {row["label"] for row in raw_summaries} == set(TEST_LABELS)
            and all(row["phase"] == "test" and row["summary"].get("overallStatus") == "PASSED"
                    and not row["summary"].get("totalNumCached")
                    and row["summary"].get("totalRunCount", DECLARATIONS[row["label"]]["shards"]) == DECLARATIONS[row["label"]]["shards"]
                    for row in raw_summaries),
            "The raw BEP has missing, repeated, cached, failing, flaky or wrong-shard test summaries")

    record_data = records["test"]
    summaries, attempts = record_data.get("test_summaries", []), record_data.get("test_attempts", [])
    require(record_data.get("tests_judged") == len(TEST_LABELS) and len(summaries) == len(TEST_LABELS)
            and len(attempts) == len(EXPECTED_SHARD_COORDINATES),
            f"Expected {len(TEST_LABELS)} judged summaries and {len(EXPECTED_SHARD_COORDINATES)} shard attempts")
    require({row.get("label") for row in summaries} == set(TEST_LABELS)
            and all(row.get("status") == "PASSED" for row in summaries), "The original labels did not all pass")
    attempt_by_coord = {}
    for attempt in attempts:
        key = (attempt.get("label"), attempt.get("run"), attempt.get("shard"), attempt.get("attempt"))
        require(key not in attempt_by_coord, f"Duplicate recorded attempt coordinate: {key}")
        attempt_by_coord[key] = attempt
    require(set(attempt_by_coord) == EXPECTED_SHARD_COORDINATES,
            "Recorded attempt coordinates do not match exact original 17 first-attempt shards")

    manifest = load(root / "artifact-manifest.json")
    manifest_paths = {row["path"] for row in manifest}
    require(len(manifest_paths) == len(manifest)
            and all(row["path"] in manifest_paths for row in outputs),
            "An advertised raw artifact has no unique retained manifest entry")
    for row in manifest:
        require(digest(root / row["path"]) == row["sha256"], f"Retained raw artifact changed: {row['path']}")

    reader_path = workspace / ".github/scripts/ci-failed-targets.py"
    sys.dont_write_bytecode = True
    specification = importlib.util.spec_from_file_location("checked_ci_failed_targets", reader_path)
    reader = importlib.util.module_from_spec(specification)
    sys.modules[specification.name] = reader
    specification.loader.exec_module(reader)

    summary_by_label = {row["label"]: row for row in summaries}
    raw_summary_by_label = {row["label"]: row for row in raw_summaries}
    qualified = []
    for target in TEST_LABELS:
        declaration = DECLARATIONS[target]
        summary = summary_by_label[target]
        raw_summary = raw_summary_by_label[target]
        shards_out = []
        forced_order_cases = set()
        for shard in range(1, declaration["shards"] + 1):
            key = (target, 1, shard, 1)
            attempt = attempt_by_coord[key]
            raw = raw_by_coord[key]
            require(attempt.get("configuration") == summary.get("configuration")
                    == raw["identity"]["configuration"]["id"] == raw_summary["identity"].get("configuration", {}).get("id")
                    and attempt.get("status") == "PASSED" and attempt.get("cached") is False
                    and attempt.get("case_evidence") == "reported_cases" and not attempt.get("case_signals"),
                    f"{key} was cached, retried, skipped, failed, empty or unjudged")
            reports = {}
            for name in ("test.xml", "test.log"):
                matches = [row for row in outputs if row["phase"] == "test" and row["label"] == target
                           and row["name"] == name and row["uri"] == attempt.get("outputs", {}).get(name)
                           and row.get("identity") == raw["identity"]]
                require(len(matches) == 1, f"Missing or ambiguous exact {name} for {key}")
                reports[name] = root / matches[0]["path"]
            require((root / "test" / attempt["xml_path"]).resolve() == reports["test.xml"].resolve(),
                    f"The reader indexed another XML report for {key}")
            case_state, case_signals = reader.case_evidence(reports["test.xml"])
            require(case_state == "reported_cases" and not case_signals,
                    f"{key} original XML is missing, unreadable, empty, skipped, retried or failing")
            with reports["test.xml"].open("rb") as stream:
                report_tree = reader.ET.parse(stream, parser=reader.ET.XMLParser(target=reader.ReportTree())).getroot()
            require(not any(child.tag in reader.CASE_TAGS
                            for node in report_tree.iter("testcase") for child in node),
                    f"{key} original XML has a skipped, failing or flaky case")
            kind = declaration["kind"]
            if kind in ("go_case_cap_static", "go_case_cap_dynamic"):
                evidence = qualify_go_case_cap(root, workspace, reader, target, declaration, attempt, reports)
            elif kind == "lean_entry":
                evidence = qualify_lean_entry(workspace, target, declaration, reports)
            elif kind == "lean_fixed_seed":
                evidence = qualify_lean_fixed_seed(target, declaration, reports)
            elif kind == "forced_order_sharded":
                evidence = qualify_forced_order_shard(root, target, declaration, shard, reports)
                overlap = forced_order_cases & set(evidence["cases"])
                require(not overlap, f"{target} repeated forced-order cases across shards: {sorted(overlap)}")
                forced_order_cases.update(evidence["cases"])
            else:
                raise ValueError(f"Unsupported wrapper kind {kind!r} for {target}")
            shards_out.append({
                "run": 1, "shard": shard, "attempt": 1, "cached": False,
                "xml": reports["test.xml"].relative_to(root).as_posix(),
                "log": reports["test.log"].relative_to(root).as_posix(),
                "evidence": evidence,
            })
        qualified.append({
            "label": target,
            "kind": declaration["kind"],
            "shards": shards_out,
            "declaration": declaration,
        })
    guard(root, workspace, "after-proof")
    require((Path.home() / ".bazelrc").read_bytes() == (root / "setup.bazelrc").read_bytes(),
            "The checked source's installed Bazel configuration changed at after-proof")

    save(root / "qualified-proof.json", {
        **identity,
        "run_id": run_id,
        "build_labels": list(BUILD_LABELS),
        "test_labels": list(TEST_LABELS),
        "labels": qualified,
        "producer_actions": actions,
        "producer_summary": producer_summary,
        "target_completion_only": TARGET_COMPLETION_ONLY,
        "comparison_base_trace": base_trace,
        "evidence_boundary": (
            "Exact 44 build labels and 13 original public test wrappers (17 first-attempt shards) at the clean "
            "first-parent candidate on this hosted run only. BEP action events establish producer action success and "
            "configuration, not producer cache status. Strict per-mnemonic linux-sandbox strategies preserve build reuse; "
            "the parent must inspect retained compact spawn logs before crediting actual producer isolation. Native Lean sh_tests and dynamic "
            "Go/forced-order wrappers use their original native verification contracts rather than fabricated static "
            "case lists. No runner capacity guarantee, full-gate pass or runtime forecast is claimed; any timeout is unqualified."
        ),
    })
    save(root / "qualification-status.json", {
        "qualified": True,
        "build_labels": len(BUILD_LABELS),
        "test_labels": len(qualified),
        "shards": len(EXPECTED_SHARD_COORDINATES),
        "producer_actions": len(actions),
    })
    print(
        f"Qualified {len(BUILD_LABELS)} isolated builds, {len(qualified)} uncached first-attempt public wrappers "
        f"({len(EXPECTED_SHARD_COORDINATES)} shards) and {len(actions)} successful prebuild producer actions."
    )
    return 0


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("source", "comparison", "resources", "guard", "record", "collect", "qualify"))
    parser.add_argument("name", nargs="?")
    parser.add_argument("--root", type=Path, default=os.environ.get("PROOF_DIR"))
    parser.add_argument("--workspace", type=Path, default=os.environ.get("GITHUB_WORKSPACE"))
    args = parser.parse_args()
    require(args.root is not None and args.workspace is not None, "Set PROOF_DIR and GITHUB_WORKSPACE, or pass their path options")
    root, workspace = args.root.resolve(), args.workspace.resolve()
    if args.action == "guard":
        require(args.name in ("before-prebuild", "before-test"), "Unknown source guard")
        guard(root, workspace, args.name)
        return 0
    if args.action == "record":
        require(args.name in ("prebuild", "test"), "Choose prebuild or test result recording")
        return record(root, workspace, args.name)
    if args.action == "collect":
        require(args.name in (None, "prebuild"), "Choose immediate prebuild or post-test artifact collection")
        return collect(root, workspace, args.name)
    require(args.name is None, "This action takes no phase or guard name")
    return globals()[args.action](root, workspace) or 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, KeyError, TypeError, AttributeError, zipfile.BadZipFile, subprocess.CalledProcessError) as error:
        print(f"i7439-storestate-proof: {error}", file=sys.stderr)
        sys.exit(1)
