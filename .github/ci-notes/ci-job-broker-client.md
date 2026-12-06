# Notes for the broker-client job

This note holds the comment that stood on the `broker-client` job of `.github/workflows/ci.yaml`,
in its own words.

## No build

The secrets broker's TypeScript client, which packages/envoy-client's broker credential imports.
It has no build: its consumers read its sources through the workspace.
