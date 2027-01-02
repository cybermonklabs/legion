// Package logmove moves Envoy's message log, and the stores beside it, from one set of NATS servers to
// another while programs write to them.
//
// Each store goes over as a mirror, which keeps each message under its own number. At the switch the old
// stores take nothing new (held), the mirrors catch up and become streams that are held too, the readers
// are set to their places, and the new stores open. Until the first of them opens, every way ends at the
// old stores again.
//
// The package keeps no state of its own. How far a move came stands in the stores: a held one names, in its
// metadata, the limits that it had before. So a command that died is started again, for the switch or for
// the way back.
package logmove
