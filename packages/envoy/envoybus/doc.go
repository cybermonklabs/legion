// Package envoybus provides named operations on Envoy's NATS bus, each type on a
// connection of its own, with no nats.go types in the API. Rooms carries document
// room frames. PrivateProjects writes the list of private projects and
// PrivateProjectsReader reads it. RoleService asks Envoy's role service under a
// private reply prefix. Envoy also uses this package to read IDs of role sends.
package envoybus
