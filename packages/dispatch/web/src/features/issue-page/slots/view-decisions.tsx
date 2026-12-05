import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { whoAmIQuery } from "../../../api/queries";
import { EVENT_FRESH } from "../../refs/reference-target";
import { useAddressTarget } from "../address-target";
import { DecisionsFilterBody } from "../decisions-filter/DecisionsFilterBody";
import { issueAddress } from "../issue-address";
import { artifactsBySlug } from "../issue-artifacts";
import { NoTooltips } from "../NoTooltips";
import { useOutlineReads } from "../outline-reads";
import { useOutlineRequest } from "../outline-request";
import { EMPTY_STATE_LINES } from "../page-words";
import { presetView } from "../presets";
import { recordedRowOf } from "./body";
import { useFirstFrame } from "./first-frame";
import { useTellsAddressDrawn } from "./refused-reads";
import type { ViewSlotProps } from "./stage";

/** Filled by INFRA-1196 part Q, "The Decisions view". */
export function ViewDecisionsSlot({
  acts,
  issue,
  onAddressDrawn,
  route,
}: ViewSlotProps): ReactNode {
  // The Decisions view (part Q's R1): the issue's asks and decisions as one list in parts, drawn
  // from the issue's one tree as the Decisions view leaves it. The stage draws this slot only
  // where the address opens Decisions (`slots/stage.tsx`).
  const { hash, search, state } = useLocation();
  const specSlug = primarySpec(issue)?.slug;
  const address = issueAddress(route, search, hash, specSlug);
  // The tree, the line of each read it is built from that stands refused, and whether every one
  // of those reads has settled (`useOutlineReads`), each under the key and with the freshness the
  // tree reads it by, so they cost no request of their own; what the page publishes of its
  // batched names read, which the body hands its rows in the render that draws them
  // (`published`), so none of them reads a reference the page asks for; and the outline's names
  // line while those reads stand failed (`names`), which the body draws over its list, since
  // every reference its rows draw waits on those names.
  const { failed, names, published, readsSettled, root } = useOutlineReads(issue);
  // Who is reading, whose own answers carry the ink rule and whose decisions stand under "Your
  // decisions": the shell's one read of who is signed in, so it costs no request of its own, and
  // kept fresh as the tree keeps it (`EVENT_FRESH`), so a press of Decisions reads it no second
  // time.
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  // The address's own node is resolved against the whole tree and then kept by the view, so an
  // address that names a node the words filter would not have matched still draws it, but for a
  // person's write-up of an answered question (below); the entry it names takes the focus, once
  // per address (R6).
  const { named, reveal } = useAddressTarget(root, address);
  // The row the entry of the reader's history records they had there (`recordedRowOf`), which
  // the list lands on, where it draws it, before the entry or the part the address names: Back
  // from a press of a line of the view's index or of a Contents entry.
  const readerRow = recordedRowOf(state);
  // Whether the list draws the node the address names, which the stage is told by the rule for
  // refused reads (`useTellsAddressDrawn`). The list draws a line of its own for the decisions
  // read and the asks read (`DecisionsFilterBody`). Where the view may tell, the body says
  // whether it draws the node (`onRevealDrawn`): only the body knows the rows it draws, and which
  // decisions are a person's write-up of an answered question, which is no row here, so that an
  // address naming one lands on the row of a question it answers where the list draws one. Where
  // the list draws none of the node - the tree holds none, the words filter matched none of the
  // questions a write-up answers, or a read the list draws no line for stands refused - the stage
  // draws the outline in the view's place, which lands on the node or says that the issue holds
  // none of it or that its read failed.
  const tells = useTellsAddressDrawn(failed, readsSettled, ["decisions", "asks"], onAddressDrawn);
  // The list is drawn at the page's first frame (`useFirstFrame`), and the view of the tree it
  // draws from is made then and not before: the stage is told by the body (`onRevealDrawn`) and
  // no part of the view is read sooner.
  const firstFrame = useFirstFrame();
  const view = useMemo(
    () => (firstFrame ? presetView(root, "decisions", address.filter, named) : undefined),
    [address.filter, firstFrame, named, root]
  );
  const artifacts = useMemo(() => artifactsBySlug(issue), [issue]);
  // What the Contents list asks of the outline, which the view takes as the outline does.
  const request = useOutlineRequest();
  return (
    <NoTooltips>
      {/* The list is drawn at the page's first frame (`useFirstFrame`), the frame the view row
          draws its controls in. */}
      {view === undefined ? null : (
        <DecisionsFilterBody
          // The reader's acts since the address was followed, which the stage watches and the
          // body's landing on a part reads: a reader who acted keeps the page as they left it.
          {...(acts === undefined ? {} : { addressActs: acts })}
          artifacts={artifacts}
          emptyLine={
            address.filter.trim() === "" ? EMPTY_STATE_LINES.decisions : EMPTY_STATE_LINES.no_match
          }
          // The view's Escape, which turns it off, comes before the list is left (part N).
          // The part the address names by its fixed fragment, which the body lands on once every
          // read the tree is built from has settled: the parts above it may grow until then.
          {...(readsSettled && address.group !== undefined ? { group: address.group } : {})}
          holdsEscape
          isClosed={issue.closed_at !== null}
          issue={issue}
          namesLine={names}
          {...(tells ? { onRevealDrawn: onAddressDrawn } : {})}
          published={published}
          reader={viewer}
          // The row the reader had, given once every read the tree is built from has settled, as
          // the part is: the parts above it may grow until then.
          {...(readsSettled && readerRow !== undefined ? { readerRow } : {})}
          request={request}
          reveal={reveal?.at(-1)?.id}
          root={root}
          view={view.root}
        />
      )}
    </NoTooltips>
  );
}
