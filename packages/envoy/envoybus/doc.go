// Package envoybus provides named operations on Envoy's NATS bus: each type uses a
// connection of its own, with no nats.go types in the API. Rooms carries the frames of a
// document's room, PrivateProjects writes the list of private projects, and
// PrivateProjectsReader reads it. RoleService asks Envoy's role service under a reply
// prefix of Dispatch's own. The ids of a send to a role are here too, since Envoy reads
// them back.
package envoybus
