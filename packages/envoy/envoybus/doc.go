// Package envoybus is Dispatch's access to Envoy's NATS bus through named operations, with no raw
// NATS handle in its public API. Each client owns one connection. Rooms carries document-room frames,
// PrivateProjects writes the private-project list, and RoleService asks Envoy's role service.
// The ids of a send to a role are here too, since Envoy reads them back.
// DispatchSessions asks Envoy's session endpoints and reads presence on one probed connection;
// a Resolve without a readable answer may have acted, while failed reads report unavailable.
// Publisher stores caller-identified messages and records a direct Send's authenticated origin only
// for a nonduplicate acknowledgement. Endpoint clients require Dispatch's own reply prefix.
package envoybus
