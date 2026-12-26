# 20261225061823_design_gate_removed

## Before pinning a release that reads `gates`

The migration's way back recreates `design_gates` empty.
A release that reads `gates` gates the step `spec` when `gates.design` is unset, and it reads a tree whose root has no gate row as a tree whose gate has not opened.
So after the way back, every tree in flight waits on a gate that no architect registered.

Before you pin the earlier image, add this key to the `legion.yaml` of every daemon that shares the database:

```yaml
gates:
  design: off
```

With `off`, the earlier release gates no step and asks no person for an approval, as this release does.

## Before upgrading to this release again

This release refuses a `legion.yaml` that holds the `gates` key.
Take the key out of `legion.yaml` before you pin this release again.

The migration's [header](../../packages/daemon/internal/store/migrations/20261225061823_design_gate_removed.up.sql) holds the way back.
