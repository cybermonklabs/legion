/** The page `forced-colours-fixture.ts` builds for `forced-colours-focus.e2e.ts`: the controls
 *  and the shapes of them that no page of the seeded harness draws, each drawn by its own
 *  component as a page draws it, and no markup or class of one copied. It is a test fixture: no
 *  route of the app serves it.
 *
 *  - A control bar (`ControlRow`) with its (i) hint and an action that opens a panel, each a
 *    `view-panel` trigger (`ViewPanel`), and a narrowing chip with its link (`filterChips`).
 *  - A control bar under 640 px with two chips and no Filter, which draws `+2 more filters`.
 *  - The search box drawn outside any bar (`SearchBox`'s own look).
 *  - A table whose rows hold a control (`TableShell`'s `holdsControls`), and one whose rows hold
 *    none, in a box narrower than it, which the browser makes a Tab stop.
 *  - The issue page's pill (`Chip`'s `pageShape="pill"` inside `NoTooltips`), pressed and at
 *    rest.
 *  - The rewrite badge (`RewriteBadge`) Rewritten and Original: a button whose pill inside it
 *    draws the ring of its focus. */
import { type ReactNode, StrictMode, useState } from "react";
import { createRoot } from "react-dom/client";
import { MemoryRouter } from "react-router-dom";

import { Chip } from "../web/src/components/Chip";
import { ControlRow } from "../web/src/components/ControlRow";
import { SearchBox } from "../web/src/components/SearchBox";
import {
  TableBody,
  TableCell,
  TableHead,
  TableHeadCell,
  TableRow,
  TableShell,
} from "../web/src/components/TableShell";
import { RewriteBadge } from "../web/src/features/inbox/RewriteBadge";
import { NoTooltips } from "../web/src/features/issue-page/NoTooltips";

/** A press the fixture answers with nothing: each part is read for its focus, never pressed. */
function nothing(): void {}

function Fixture(): ReactNode {
  const [hintOpen, setHintOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [ownQuery, setOwnQuery] = useState("");
  return (
    <MemoryRouter>
      <main style={{ display: "grid", gap: 32, padding: 32 }}>
        <section aria-label="A bar with a hint and an action's panel">
          <ControlRow
            actions={[
              {
                icon: null,
                label: "Save view",
                onPress: nothing,
                panel: () => <p>Name the view.</p>,
              },
            ]}
            chips={[
              {
                label: "Status: Todo",
                link: { label: "Open the Todo column", to: "/" },
                remove: nothing,
              },
            ]}
            hint={{
              children: () => <p>What this list holds.</p>,
              label: "About this list",
              onOpenChange: setHintOpen,
              open: hintOpen,
            }}
            search={{ label: "Search the fixture", onChange: setQuery, value: query }}
          />
        </section>
        <section aria-label="A narrow bar" style={{ width: 400 }}>
          <ControlRow
            chips={[
              { label: "Status: Todo", remove: nothing },
              { label: "Label: docs", remove: nothing },
            ]}
          />
        </section>
        <section aria-label="A search box on its own">
          <SearchBox label="Search on its own" onChange={setOwnQuery} value={ownQuery} />
        </section>
        <section aria-label="A table">
          <TableShell holdsControls label="Rows that hold a control">
            <TableHead>
              <TableHeadCell>Key</TableHeadCell>
              <TableHeadCell>Action</TableHeadCell>
            </TableHead>
            <TableBody>
              <TableRow>
                <TableCell>CORE-1</TableCell>
                <TableCell>
                  <button onClick={nothing} type="button">
                    Revoke
                  </button>
                </TableCell>
              </TableRow>
            </TableBody>
          </TableShell>
        </section>
        {/* Rows that hold no control, in a box narrower than the table: the box scrolls, and
            the browser makes it a Tab stop a reader scrolls by keys (`holdsControls`). */}
        <section aria-label="A table that scrolls" style={{ width: 240 }}>
          <TableShell label="Rows that hold no control">
            <TableHead>
              <TableHeadCell>Key</TableHeadCell>
              <TableHeadCell>Summary</TableHeadCell>
            </TableHead>
            <TableBody>
              <TableRow>
                <TableCell>CORE-1</TableCell>
                <TableCell wrap="nowrap">
                  A summary longer than the box, so the box scrolls sideways
                </TableCell>
              </TableRow>
            </TableBody>
          </TableShell>
        </section>
        <section aria-label="The issue page's pills">
          <NoTooltips>
            <Chip onClick={nothing} pageShape="pill" selected>
              Pressed
            </Chip>
            <Chip onClick={nothing} pageShape="pill" selected={false}>
              At rest
            </Chip>
          </NoTooltips>
        </section>
        <section aria-label="The rewrite badge" style={{ display: "flex", gap: 32 }}>
          <RewriteBadge
            onToggle={nothing}
            rewrite={{ state: "rewritten" }}
            showingOriginal={false}
          />
          <RewriteBadge onToggle={nothing} rewrite={{ state: "rewritten" }} showingOriginal />
        </section>
      </main>
    </MemoryRouter>
  );
}

const root = document.getElementById("root");
if (root === null) throw new Error("the fixture's document holds no #root");
createRoot(root).render(
  <StrictMode>
    <Fixture />
  </StrictMode>
);
