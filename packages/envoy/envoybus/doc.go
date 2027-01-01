// Package envoybus is Dispatch's access to Envoy's NATS bus: named operations, each type on a
// connection of its own, and no nats.go type in its API. Rooms carries the frames of a document's
// room, PrivateProjects writes the list of private projects, and RoleService asks Envoy's role
// service under a reply prefix of Dispatch's own. The ids of a send to a role are here too, since
// Envoy reads them back.
//
// PrivacyAnswer writes whether anything is private, and SessionAccess answers the listeners' questions
// about a session.
//
// DispatchSessions asks the listeners' endpoints about sessions, under a reply prefix of Dispatch's
// own too, and reads who is present. Publisher stores a message under the id that its caller gives,
// and writes the origin record of a person's direct Send, which a listener reads back.
package envoybus
