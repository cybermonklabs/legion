// Package configtest holds the keys that every legion.yaml of a test needs, whatever the test is about.
package configtest

// Daemon are the keys without which no legion.yaml starts a daemon, beside the daemon's project, its database and its
// state directory: where its Dispatch is, where its NATS server is, and that it takes its intake by its own scope.
// dispatch_token_file names no file, since only a start reads it.
const Daemon = `dispatch_url: http://127.0.0.1:1
dispatch_token_file: /var/run/legion/DISPATCH_TOKEN
nats_urls: [nats://127.0.0.1:1]
scoped_nats_intake: true
`

// Workflow is Daemon, with an entry for project under projects and the two GitHub Apps.
func Workflow(project string) string {
	return Daemon + `projects:
  ` + project + `: {}
github_apps:
  implement: {app_id: "1", private_key: implement-test-key}
  review: {app_id: "2", private_key: review-test-key}
`
}
