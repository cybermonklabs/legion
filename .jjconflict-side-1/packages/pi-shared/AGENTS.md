# Pi Shared

`@legion/pi-shared` is a private workspace package, never published, that two of the Oh My Pi plugins compile in: `@sjawhar/pi-envoy` and `@sjawhar/pi-legion`.
`ARCHITECTURE.md` holds its design: its parts, the interface between the two plugins, and the invariants both plugins keep, with their reasons.

## Rules

- See [The interface between the plugins](ARCHITECTURE.md#the-interface-between-the-plugins) for lookup, versioning and the daemon load probe.

- When bumping `ENVOY_PLUGIN_INTERFACE_VERSION`, update the expected version in `packages/daemon/internal/daemon/promptreferences_omp_test.go` in the same commit.
