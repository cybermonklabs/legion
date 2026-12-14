// Package coretest holds the cases that need both cores: its test router gives each event to its
// core and turns each cross-core effect into the other core's event, as the composed step
// (internal/core/daemon) does. The composed step is written elsewhere; these cases hold the cores
// to what they owe each other until it exists.
package coretest
