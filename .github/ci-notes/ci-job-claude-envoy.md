# Notes for the claude-envoy targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from claude-envoy.
A value's own arithmetic stays beside the value.

[Source context for “What the lint job runs” copied from ci.md](ci-job-lint.md#what-the-lint-job-runs)

## claude-envoy/private-names

### What the lint job runs

Target: `//packages/claude-envoy:check_private_names_public`
The step it was: the public private-name scan of the Claude Code plugin's built dist/ and legion/, the claude-envoy job's private-names job before, which scanned them in the packed tarball
