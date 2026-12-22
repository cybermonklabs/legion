/**
 * The draft matrix's coverage list, sign-in (INFRA-1503): each composer census item that
 * `draft-matrix.sign-in.test.tsx` answers for, held to one of its tests or to one of the numbered
 * reasons below, as `__tests__/composer-census/coverage.ts` says.
 */
import { answers, type CoverageEntry } from "./__tests__/composer-census/coverage";

/** The numbered reasons, said here alone, which the matrix file's header points to. */
const REASONS = {
  1: "1. Run under each client: TanStack's own, which the other app-shell rows use, and `DispatchQueryClient`, built as `main.tsx` builds it. While the check holds no answer the first joins a check still out, and the second waits for it and asks again once it lands, so a page that only invalidates draws alice under the first, and alice and then bob under the second.",
  2: '2. `app-sign-out.test.tsx`, "a composer\'s typed text is not shown to another person signed in from another tab", is this cell, and it is not repeated here.',
  3: "3. Signed out (`signedOut`), the page takes the shell and every composer away, which `app-sign-out.test.tsx` holds to the same rule as (2).",
  4: "4. In `AppShell`, above every host, the layout draws the shell around the page: the compact header with its Menu and the Inbox's Peek (whose drawer is the Inbox files' reason), the navigation drawer and the focus it keeps (`useDialog`), the sidebar or its rail, or in the compact layout an empty column the stylesheet draws only from `xl`, which holds the sidebar's place until the layout follows the window there (`isCompactViewport`), the main column's classes and its statement that the document scrolls its content (`DOCUMENT_SCROLL_ATTRIBUTE`), by which the foot's hook gives `<main>` its end room below the page (`useFootInset`), and the keyboard fit of a page that fills the screen (`useKeyboardFit`). Each draws or moves something beside the route element and the margin a host is in, never them, so no composer moves, and the rows above make their moves at the test page's width.",
  5: "5. On the new issue page, once its reader turns it on (`issueFrame`), the shell draws the frame's icon rail beside the page where the width allows it (`railFits`, `iconRailShown`) in place of the sidebar and its rail, its navigation sheet over the page at every width (`shellNavigation`: the rail's foot control and the header's `☰` open it), and no compact header of its own, and it draws the navigation's contents compact there (`NavigationContents`' `compact`). On a phone the Inbox page's own bar opens the same sheet (`shellNavigation` for `inboxOnPhone`), where the shell draws no compact header. Each draws or moves something beside the route element and the margin a host is in, as (4) says, so no composer moves.",
  6: "6. AppShell dismisses the Open agents sheet when leaving the live route or the compact layout. The sheet is beside the route and contains only the open list and its controls, not a draft field.",
  7: "7. The agent workspace measures room, chooses visible sessions and normalizes their address. It keeps a rejected right pane's row and never draws a second compact pane. These branches do not move a draft field in the shell's route or margin. In a live conversation the registry keeps the draft by session when the pane sleeps or moves, as the workspace state browser row checks.",
  8: "8. The workspace derives the title and transfers keyboard focus after a pane closes or the view narrows. These branches focus an existing pane or area, or hold the reader's press until the measured width commits. They do not re-key that pane's composer or change the shell's route or margin.",
  9: "9. The divider sets only the share of the measured pane area. The next-agent control appears only in one pane with another open row. Neither branch draws, hides, or moves a draft field.",
  10: "10. The workspace checks whether an agent can open beside the current pane. The same rule gates the row control, its shortcut and pane navigation. It does not hide or re-key a composer. A rejected open keeps both the pane assignment and its drafts.",
  11: "11. Before the split narrows, the workspace's measure of the pane area (`measuredComposerRoom`) reserves the retained composer's rendered height, then commits or releases that reservation once the width commits, and releases it when the area measures wide again before that commit. The minimum height changes neither the textarea's key nor its draft address, and fitting resumes when the reader edits or the viewport changes. `agent-workspace.e2e.ts`'s wrapping-draft row checks the unchanged draft and retained transcript through the passive narrowing and multiline autosizing afterward.",
  12: "12. A focus into the left pane leaves the workspace's selection empty, which every reader of the selection takes as the left pane's (`select`). The branch changes no pane, route or margin, and draws, hides, re-keys or moves no draft field.",
} as const;

export const coverage: readonly CoverageEntry[] = [
  ...answers(
    "AuthGate | AuthenticatedApp | conditional | (shellFor === whoAmI.data.login) ? …",
    {
      row: "an older check answering after another person's sign-in draws no shell for the person before (QueryClient)",
    },
    {
      row: "an older check answering after another person's sign-in draws no shell for the person before (DispatchQueryClient)",
    },
    { row: "the same person's sign-in from another tab keeps the shell and the words typed in it" },
    {
      row: "after a reload, a composer whose reads the query client holds as the shell is drawn opens on the draft the tab kept",
    },
    {
      row: "a lapse, then the same person's sign-in, opens the composer on the words typed before the lapse",
    },
    {
      row: "a sign-out, then the same person's or another person's sign-in, opens the composer empty and leaves the tab none of the person's drafts",
    },
    {
      row: "a sign-out in another tab, then the same person's or another person's sign-in, opens the composer empty and leaves the tab none of the person's drafts",
    },
    { reason: REASONS[1] },
    { reason: REASONS[2] }
  ),
  ...answers(
    "AuthGate | AuthenticatedApp | early return | if (whoAmI.isPending) return …",
    {
      row: "an older check answering after another person's sign-in draws no shell for the person before (QueryClient)",
    },
    {
      row: "an older check answering after another person's sign-in draws no shell for the person before (DispatchQueryClient)",
    }
  ),
  ...answers(
    "AuthGate | AuthenticatedApp | early return | if (signedOut) return …",
    {
      row: "a lapse, then the same person's sign-in, opens the composer on the words typed before the lapse",
    },
    {
      row: "a sign-out, then the same person's or another person's sign-in, opens the composer empty and leaves the tab none of the person's drafts",
    },
    {
      row: "a sign-out in another tab, then the same person's or another person's sign-in, opens the composer empty and leaves the tab none of the person's drafts",
    },
    { reason: REASONS[3] }
  ),
  ...answers(
    "AuthGate | AuthenticatedApp | conditional | if (whoAmI.data !== undefined)",
    {
      row: "an older check answering after another person's sign-in draws no shell for the person before (QueryClient)",
    },
    {
      row: "an older check answering after another person's sign-in draws no shell for the person before (DispatchQueryClient)",
    },
    { row: "the same person's sign-in from another tab keeps the shell and the words typed in it" }
  ),
  ...answers("AppShell | InboxDrawer | form | <div className>", { reason: REASONS[4] }),
  ...answers("AppShell | MarginColumn | form | <div className>", { reason: REASONS[4] }),
  ...answers("AppShell | - | form | (isCompactViewport && !issueFrame && !inboxBarOnPhone) ? …", {
    reason: REASONS[4],
  }),
  ...answers("AppShell | - | form | (inboxBarOnPhone) ? …", { reason: REASONS[4] }),
  ...answers("AppShell | - | form | ((isCompactViewport || issueFrame) && navigationOpen) ? …", {
    reason: REASONS[4],
  }),
  ...answers("AppShell | - | form | (!issueFrame && !fillsViewport) ? …", { reason: REASONS[4] }),
  ...answers("AppShell | - | form | (isCompactViewport) ? …", { reason: REASONS[4] }),
  ...answers("AppShell | - | form | (fillsViewport) ? …", { reason: REASONS[4] }),
  ...answers(
    "useKeyboardFrame | - | form | if (!enabled || element === null || viewport == null) return …",
    { reason: REASONS[4] }
  ),
  ...answers("useDialog | - | form | (open) ? …", { reason: REASONS[4] }),
  ...answers("useDialog | - | form | if (!open) return …", { reason: REASONS[4] }),
  ...answers("AppShell | - | form | ((issueFrame && !railFits) || inboxOnPhone) ? …", {
    reason: REASONS[5],
  }),
  ...answers("AppShell | - | form | isCompactViewport || …", { reason: REASONS[5] }),
  ...answers("AppShell | - | form | (iconRailShown) ? …", { reason: REASONS[5] }),
  ...answers(
    "AppShell | - | form | if (agentSheetOpen && (!workspace.shown || !isCompactViewport))",
    {
      reason: REASONS[6],
    }
  ),
  ...[
    "(canSplit) ? …",
    "(!settling && requestedRight !== null && right === null && pendingPaneFocus.paneEntry === requestedRight) ? …",
    "if (requestedRight !== null && right === null)",
    "if (!shown || invalid !== null || settling || left === null) return …",
    'if (restore || (right === null && new URLSearchParams(location.search).has("beside")))',
    "(sessionId === (left ?? invalid)) ? …",
    "(selected === right) ? …",
  ].flatMap((form) => answers(`useAgentWorkspace | - | form | ${form}`, { reason: REASONS[7] })),
  ...[
    '(active === "right") ? …',
    'if (narrow && paneElement(box, "right") !== null && focused !== null && box.contains(focused) && !paneElement(box, "left")?.contains(focused))',
    "if (narrow && changed && box.parentElement?.contains(focused))",
    "(left === null) ? …",
    "if (target === null) return …",
    'if (focused === null || right !== null || paneElement(area.current, "left") === null) return …',
  ].flatMap((form) => answers(`useAgentWorkspace | - | form | ${form}`, { reason: REASONS[8] })),
  ...[
    "if (areaWidth === null || !canSplit) return …",
    "(left === null || right !== null || opened.length < 2) ? …",
  ].flatMap((form) => answers(`useAgentWorkspace | - | form | ${form}`, { reason: REASONS[9] })),
  ...[
    "if (!canSplit) return …",
    "if (left === null) return …",
    "if (right === null && sessionId === left) return …",
  ].flatMap((form) => answers(`useAgentWorkspace | - | form | ${form}`, { reason: REASONS[10] })),
  ...answers("useAgentWorkspace | - | form | if (right === null)", { reason: REASONS[11] }),
  ...answers("useAgentWorkspace | - | form | (current === null && sessionId === left) ? …", {
    reason: REASONS[12],
  }),
];
