//go:build leancopy && cgo

// Package leancopy names the Lean copy of the composed step's obligation table for leanlink: the
// exports of the Lean module Cores.Daemon.TableLink, whose archive is lake build
// Cores.Daemon.TableLink:archive in internal/core/lean. Its encoders, readers and marks of the
// table's types are in codec.go.
package leancopy

/*
#include <lean/lean.h>

lean_object* initialize_cores_Cores_Daemon_TableLink(uint8_t builtin);
lean_object* cores_daemon_table_load(lean_object* bytes);
lean_object* cores_daemon_table_step(lean_object* state, lean_object* bytes);
lean_object* cores_daemon_table_roundtrip(uint32_t kind, lean_object* bytes);

static void* lc_init(void) { return (void*)initialize_cores_Cores_Daemon_TableLink; }
static void* lc_load(void) { return (void*)cores_daemon_table_load; }
static void* lc_step(void) { return (void*)cores_daemon_table_step; }
static void* lc_roundtrip(void) { return (void*)cores_daemon_table_roundtrip; }
*/
import "C"

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var Table = leanlink.Module{Name: "Cores.Daemon.TableLink", InitFn: C.lc_init(), LoadFn: C.lc_load(),
	StepFn: C.lc_step(), RoundTripFn: C.lc_roundtrip()}
