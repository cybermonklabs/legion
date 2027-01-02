// Package events holds the types and the payloads of Dispatch's events, a file for each subject.
package events

// GitHubRepositoryInvalidatedEvent is the type of the event that Dispatch's delivery intake
// appends when a verified GitHub event ends the authority of one or more repositories
// (delivery's applyGitHubAuthority). Its payload is GitHubRepositoryInvalidatedEventPayload.
const GitHubRepositoryInvalidatedEvent = "github_repository.invalidated"

// GitHubRepositoryInvalidatedEventPayload is `github_repository.invalidated`: a verified GitHub
// event moved the invalidation generation of the repositories it names. RepositoryIDs are their
// numeric GitHub ids as decimal strings, the ids that the snippet route sends in
// X-Dispatch-Snippet-Repository-ID. EveryRepository is true where the event named every
// repository, and then RepositoryIDs is empty; a limited member gets each of these events in that
// form, since a repository can be another project's. A browser deletes each snippet answer it keeps of a
// named repository, and each kept answer without lines, which names no repository; it withdraws
// those repositories' drawn snippets, discards a read of them still in flight and asks for none of
// them again on a body already open. The event grants nothing, and it changes no document. A
// repository belongs to no project, so the event names no owner: the outbox publishes it
// nowhere, and it never notifies (events.Quiet).
type GitHubRepositoryInvalidatedEventPayload struct {
	RepositoryIDs   []string `json:"repository_ids"`
	EveryRepository bool     `json:"every_repository"`
}
