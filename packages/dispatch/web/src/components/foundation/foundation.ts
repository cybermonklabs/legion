/**
 * The foundation measurement: one commit that builds Dispatch's web app on today's components
 * or on one candidate library, chosen at
 * build time by `VITE_FOUNDATION`:
 *
 * - unset or `today`: today's components, as `main` draws them;
 * - `radix`: Radix Primitives, as shadcn/ui's classic components use them (`@radix-ui/react-*`,
 *   and `cmdk` for the searchable list, as shadcn/ui's Combobox builds it);
 * - `base-ui`: Base UI (`@base-ui/react`), shadcn/ui's current default;
 * - `react-aria`: React Aria Components (`react-aria-components`);
 * - `mantine`: Mantine (`@mantine/core`), with its own stylesheet (`mantine/root.tsx`).
 *
 * Each control kind Dispatch draws by hand has one module here that picks its variant
 * (`display-menu.ts`, `action-menu.ts`, `popover.ts`, `dialog.ts`, `select.ts`,
 * `multi-select.ts`, `tooltip.ts`, and `root.tsx` for what a library needs at the app's root).
 * Each picks with `import.meta.env.VITE_FOUNDATION === "<name>"`, which Vite writes as a constant,
 * so the build folds the choice and keeps one library alone. Every module under this directory
 * is free of side effects for the build (`foundationVariants` in `web/vite.config.ts`), so a library
 * a build does not choose leaves nothing in it, its stylesheet included.
 *
 * The call sites routed through these modules, one or more of each kind on its real page:
 *
 * - menu: the Inbox's **View** (`ControlRow`'s display menu), and the ask card's **More actions**
 *   (`SplitButton`'s menu);
 * - popover: the ask card's asker popover, which holds `Reaches N` (`ask-body/AskAsker.tsx`);
 * - dialog: **Decline to answer** (`ask-body/DeclineControl.tsx`);
 * - select: the priority picker (`issue/PriorityControl.tsx`'s `PriorityEditor`);
 * - multi-select: the Inbox Filter panel's field pickers (`inbox/Inbox.tsx`);
 * - tooltip: the copy buttons' names (`components/CopyButton.tsx`).
 *
 * `node web/foundation-probe/probe.mjs <probe-dist> <result.json> <variant>` records each variant's
 * keys, focus and placement on a separate fixed-data page (`web/foundation-probe/`). That page
 * never contributes assets to the app's measured build. The variants replace only the sites
 * listed above, not every legacy control elsewhere in the app.
 */

/** The names `VITE_FOUNDATION` takes. */
export type FoundationName = "today" | "radix" | "base-ui" | "react-aria" | "mantine";
