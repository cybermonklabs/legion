// Package rolerules holds the number that says whether the daemon of a worker image was tested against the role
// service itself.
package rolerules

// RoleRules is the value of the label org.cybermonklabs.envoy.role-rules of the daemon's image. A deployment reads the
// label before it starts the image where the role service serves the Legion roles, and refuses a lower value and an
// image without the label. 2 says that this daemon was tested against the role service itself. It is the daemon's only
// value: the Envoy image has a label of this name with a list of its own, which speaks of its listener.
const RoleRules = 2
