// Package rolerules holds the number that says what the daemon of a worker image promises about role messages.
package rolerules

// RoleRules is the value of the label org.cybermonklabs.envoy.role-rules of the daemon's image: what a daemon of this
// build promises about role messages. A deployment reads the label before it starts the image where the role service
// serves the Legion roles, and refuses a lower value and an image without the label. It counts on the scale of
// the Envoy image's label (packages/envoy/internal/rolerules). Of its values the daemon has one:
//
//   - 2: the daemon sends a refused message again under a new key, reads its stored notices, sends to roles through the
//     role service where role_service is set, and lets no answer about an earlier holder change anything.
const RoleRules = 2
