# Part 13, pull request A: notes for whoever continues

Scope: pull request A alone, branch `legion/INFRA-9351.login-without-cipher`. Steps 2 to 4 (the component's core, the component, the guides) belong to another builder. Plan version 17 governs.

## Done: `envoy-login migrate`

- Newest commit: branch `legion/INFRA-9351.wip-alone-3`, d995799e431193d3302121195c4aa3ca029d6727.
- Base: d59d1da988dca656e32b1ea54e3b5ac64045bb05 (part 5, rows 1 to 3, `legion/INFRA-9351.wip-start-3`). `main` is not in it.
- On a newer base take two files anew and add the change again: `packages/envoy/internal/cipher/config/BUILD.bazel` (one line, `nats_login_database.go`), and `docs/site/src/content/docs/broker/operate.md` (one section, "The NATS login's tables without the broker", before "After a restore of the broker's database"). All other files are new.
- Labels: `//packages/envoy/internal/envoylogin:envoylogin_test`, `//packages/envoy/cmd/envoy-login:envoy-login_test`, `//packages/envoy/internal/cipher/config:config_test`, `//packages/envoy/internal/cipher/logindb:logindb_test`, `//packages/envoy/checks/subject-order:subject_order_test`, `//packages/envoy/cmd/cipher-refgen:cipher-refgen_test`, `//docs/site:broker_reference_test`, `//docs/site:broker_refusals_test`, `//:gazelle_test`, `//:changelog_fragments_test`.
- `//:gazelle_test` is red at the base for `packages/envoy/cmd/cipherd/BUILD.bazel`. Part 5 mends that.
- Red variants: branches `wip-alone-red1` (the command does nothing), `wip-alone-red2` (no look at later changes, with the tests of plan version 15), `wip-alone-red3` (each later database is refused), `wip-alone-red4` (no look at later changes).
- Left to part 6: the image, the README, the architecture notes, and the program without a command.

## Next: `ENVOY_LOGIN_WITHOUT_CIPHER`

- Waits for a branch of part 6. The note and the series of the copying, and the looks, wait for part 7 B. The row about `hub end --without-cipher` waits for part 8 and comes last.
- It also brings its row in the guide's table of settings, a few lines on what it is for, and its own text in the changelog.
