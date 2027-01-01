// A shortcut scope of the keymap (features/shell/keymap.ts). Each `*.scope.ts` file of a feature
// exports `contribution`, the scope that the feature pushes, with the label and the place of its
// section in the `?` help. web/scripts/contributions/kinds/scope.ts reads its literals and writes
// SCOPES and KeymapScope into ids.generated.ts, in the order of `order`; no code imports the file.

export interface ShortcutScopeContribution {
  /** The scope's name, as `useKeymap` and `useKeymapScope` take it. */
  readonly id: string;
  /** The heading of the scope's section in the `?` help. */
  readonly label: string;
  /** The section's place in the help: lower first. */
  readonly order: number;
}
