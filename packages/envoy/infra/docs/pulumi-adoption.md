# Proving a move with a preview

[Envoy infrastructure](../README.md)

A preview proves a move onto a component. Apply it only when the preview:

- shows every adopted resource as `same`, and no step for its old root-level name;
- updates, replaces and deletes nothing, apart from what the component's own section says its move
  replaces or deletes;
- creates only what exists only in Pulumi state: the components themselves, and provider resources
  (`pulumi:providers:*`) such as an explicit provider you pass a component and the plugin's own
  default provider, `pulumi:providers:envoy-infra`;
- changes no stack output, apart from an export that the component's own section says its move
  removes.

This lists every step that is not `same`:

```sh
pulumi preview --json --show-sames | jq -r '.steps[] | select(.op != "same") | "\(.op) \(.urn)"'
```

It does not show a changed stack output, since that leaves the stack's own step `same`. A plain
`pulumi preview` lists each changed output under `Outputs:`.

