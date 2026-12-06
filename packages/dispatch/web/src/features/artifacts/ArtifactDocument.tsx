import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { ambiguousItems, api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { Artifact, IDCandidate } from "../../api/types";
import type { EventFreshness } from "../../hooks/useIsHuman";
import { AddressRedirect, addressWithParam, usePageAddress } from "../../lib/page-address";
import type { EditorHandle } from "../doc/editor";
import type { Highlight } from "../doc/highlight";
import { type DocumentToolbar, ProofDocument, type ProofDocumentProps } from "../doc/ProofDocument";
import { ItemMatchList } from "../issue/ItemMatchList";
import type { MarginOwner } from "../margin/useMarginItems";
import { useWholeRouteRead } from "../refs/reference-target";
import type { DispatchReferenceRoute } from "../refs/routes";

/** The item a document address names, as `?comment=` or `?ask=` writes it. Its id may be written
 *  short, which only the reference it stands for can resolve. */
interface SelectedItem {
  id: string;
  kind: "ask" | "comment";
}

/** The reference the address names: the item under the owner of the document it was written on,
 *  which is the owner the server resolves a short id inside, as it does for the item routes. */
function itemReference(owner: MarginOwner, item: SelectedItem): DispatchReferenceRoute {
  return owner.kind === "issue"
    ? { id: item.id, key: owner.key, kind: item.kind }
    : { item, kind: "document", project: owner.project, slug: owner.slug };
}

/** The id `route` holds for an item of `kind`, once its short ids have been replaced; undefined
 *  for an answer that named a record of another kind. */
function itemId(route: DispatchReferenceRoute, kind: SelectedItem["kind"]): string | undefined {
  if (route.kind === "document") {
    return route.item?.kind === kind ? route.item.id : undefined;
  }
  return route.kind === kind ? route.id : undefined;
}

/** Where a document address's `?comment=` or `?ask=` lands, the query half of what
 *  `useItemLanding` does for `/issues/KEY/asks|comments|messages/<id>`. */
interface SelectedItemLanding {
  /** The matches an ambiguous short id named, for the list the item routes show; undefined for
   *  every other answer. */
  candidates: readonly IDCandidate[] | undefined;
  /** The item's whole id, the only id it is ever read under: undefined while a short id is
   *  being resolved and for one that names nothing here, which reads as an unknown id does. */
  id: string | undefined;
  /** The address with the whole id in place of the short one, or undefined where the address
   *  already holds it and there is nothing to replace. */
  rewrite: string | undefined;
}

/**
 * Resolves the id the address writes for `item`, then says what the page should do with it: a
 * whole id is kept as written and read under itself, with no added request; a short one is
 * resolved through the reference it stands for (`GET /references?to=`), as every other surface
 * resolves one, and the address is then replaced with the whole id so what a reader copies off
 * the page is unambiguous.
 */
function useSelectedItem(owner: MarginOwner, item: SelectedItem | undefined): SelectedItemLanding {
  const address = usePageAddress();
  const route = item === undefined ? undefined : itemReference(owner, item);
  // Only an id written short is resolved; the hook reads nothing for a route that writes every
  // id whole.
  const { prefix, resolution, route: answered } = useWholeRouteRead(route);
  const whole =
    item === undefined || answered === undefined ? undefined : itemId(answered, item.kind);
  const candidates = prefix === undefined ? undefined : ambiguousItems(resolution.error);
  if (item === undefined || whole === undefined || whole === item.id) {
    return { candidates, id: whole, rewrite: undefined };
  }
  return { candidates, id: whole, rewrite: addressWithParam(address, item.kind, whole) };
}

/**
 * `useSelectedItem` for another page that lands an address's item: the new issue page's outline
 * on an ask or a comment `?ask=` or `?comment=` names, and the document it opens on one `?mark=`
 * names (part N's R6). The item is resolved as a document's address resolves one, and an id
 * written short is replaced with the whole id under `param`, the query parameter the address
 * named it by: its kind's, or `mark`.
 */
export function useAddressedItem(
  owner: MarginOwner,
  item: SelectedItem | undefined,
  param: "ask" | "comment" | "mark" | undefined = item?.kind
): SelectedItemLanding {
  const address = usePageAddress();
  const landing = useSelectedItem(owner, item);
  if (
    landing.rewrite === undefined ||
    landing.id === undefined ||
    param === undefined ||
    param === item?.kind
  ) {
    return landing;
  }
  return { ...landing, rewrite: addressWithParam(address, param, landing.id) };
}

export function ArtifactDocument({
  artifact,
  askId,
  commentId,
  freshness,
  highlightTerm,
  isClosed,
  owner,
  onBlockLanded,
  onToolbarChange,
  onVersionChange,
  requirementCoverage,
  showDiff,
  version,
}: {
  artifact: Artifact;
  askId?: string;
  commentId?: string;
  /** How the document's reads of who is reading, its decisions and an open question's thread are
   *  kept fresh, where its host keeps them fresh by events (the new issue page's opened document,
   *  `EVENT_FRESH`); by default, the app's. */
  freshness?: EventFreshness;
  highlightTerm?: string;
  isClosed: boolean;
  owner: MarginOwner;
  /** Called as the document's landing on the block a `#b-` address names reaches that block
   *  (`ProofDocument`'s `onBlockLanded`): where the host puts the focus on it. */
  onBlockLanded?(handle: EditorHandle, blockId: string): void;
  showDiff: boolean;
  onToolbarChange?(toolbar: DocumentToolbar | undefined): void;
  onVersionChange: (version: number | null) => void;
  /** The live spec's coverage read, for the Spec panel's document alone
   *  (`ProofDocumentProps.requirementCoverage`). */
  requirementCoverage?: ProofDocumentProps["requirementCoverage"];
  version: number | undefined;
}): ReactNode {
  const user = useQuery({ ...whoAmIQuery(), ...freshness });
  const selected: SelectedItem | undefined =
    commentId === undefined
      ? askId === undefined
        ? undefined
        : { id: askId, kind: "ask" }
      : { id: commentId, kind: "comment" };
  const landing = useSelectedItem(owner, selected);
  // The ask is read under its whole id alone: a prefix is no key anything is cached under. The
  // comment list is the document's own, the same read whichever comment the address names.
  const askRead = selected?.kind === "ask" ? landing.id : undefined;
  const comments = useQuery({
    enabled: commentId !== undefined,
    queryKey:
      owner.kind === "issue"
        ? ["comments", owner.key, artifact.id]
        : ["artifact", owner.artifactId, "comments"],
    queryFn: () =>
      owner.kind === "issue"
        ? api.listComments(owner.key, artifact.id)
        : api.listArtifactComments(owner.artifactId),
  });
  const ask = useQuery({
    enabled: askRead !== undefined,
    queryKey: ["ask", askRead],
    queryFn: () => {
      if (askRead === undefined) {
        throw new Error("Selected ask query requires an ask id.");
      }
      return api.getAsk(askRead);
    },
  });
  const selectedItem =
    selected === undefined
      ? undefined
      : selected.kind === "ask"
        ? ask.data?.ask
        : comments.data?.find((item) => item.id === landing.id);
  const anchor = selectedItem?.anchor;
  const highlight: Highlight | undefined =
    selectedItem === undefined ||
    anchor === null ||
    anchor === undefined ||
    (anchor.orphaned && version === undefined) ||
    anchor.artifact_id !== artifact.id
      ? undefined
      : {
          by: `${selectedItem.author.kind}:${selectedItem.author.id}`,
          id: selectedItem.id,
          quote: anchor.quote,
        };

  if (user.data === undefined) {
    return <p>Loading document…</p>;
  }

  // An ambiguous short id is the one answer that replaces the document: the reader picks which
  // item they meant, from the list the item routes show, at the address they followed.
  if (landing.candidates !== undefined && selected !== undefined && owner.kind === "issue") {
    return (
      <ItemMatchList
        candidates={landing.candidates}
        route={{ id: selected.id, key: owner.key, kind: selected.kind }}
      />
    );
  }

  return (
    <>
      {/* The replaced address adds no history entry, so Back still leaves the page the reader
          came from; the document stays mounted through it. */}
      {landing.rewrite === undefined ? null : <AddressRedirect to={landing.rewrite} />}
      <ProofDocument
        artifact={artifact}
        freshness={freshness}
        highlight={highlight}
        highlightTerm={highlightTerm}
        insertMenus
        isClosed={isClosed}
        onBlockLanded={onBlockLanded}
        onToolbarChange={onToolbarChange}
        owner={owner}
        sharedUndo
        showDiff={showDiff}
        key={artifact.id}
        onVersionChange={onVersionChange}
        requirementCoverage={requirementCoverage}
        user={user.data}
        version={version}
      />
    </>
  );
}
