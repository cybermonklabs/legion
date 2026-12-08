// Package textcheck holds the tests whose subject is text rather than behaviour: Go source
// parsed for a lint rule, a README, a guide, a prompt, a pinned constant. None of them needs a
// database or a container, so they are kept apart from the product packages whose suites do.
// Each reaches its subject by a relative path from this directory, and its target's data in
// BUILD.bazel holds that subject, but the checks that hold the guide to the daemon's migrations:
// they import internal/store/migrations, whose closure is those migrations and the rule of their
// names, so the guide's list of migrations and each way back held to a migration's header read
// the set the daemon embeds, through that dependency and no other package of the daemon.
package textcheck
