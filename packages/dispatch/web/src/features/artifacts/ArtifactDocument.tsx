import type { Artifact, IDCandidate } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import type { ComponentProps, ComponentType, ReactNode } from "react";
import { ambiguousItems, api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { AddressRedirect, addressWithParam, usePageAddress } from "../../lib/page-address";
import { DocumentParagraphsActive } from "../doc/document-paragraphs";
import type { Highlight } from "../doc/highlight";
import { type DocumentToolbar, ProofDocument, type ProofDocumentProps } from "../doc/ProofDocument";
import type { ItemMatchList } from "../issue/ItemMatchList";
import type { MarginOwner } from "../margin/useMarginItems";
import { useWholeRouteRead } from "../refs/reference-queries";
import { usePageReadsPending } from "../refs/reference-reads-together";
import type { DispatchReferenceRoute } from "../refs/routes";

interface SelectedItem {
  id: string;
  kind: "ask" | "comment";
}

type OwnerProps =
  | {
      ItemMatches: ComponentType<ComponentProps<typeof ItemMatchList>>;
      owner: Extract<MarginOwner, { kind: "issue" }>;
    }
  | { ItemMatches?: undefined; owner: Extract<MarginOwner, { kind: "document" }> };

function itemReference(owner: MarginOwner, item: SelectedItem): DispatchReferenceRoute {
  return owner.kind === "issue"
    ? { id: item.id, key: owner.key, kind: item.kind }
    : { item, kind: "document", project: owner.project, slug: owner.slug };
}

function itemId(route: DispatchReferenceRoute, kind: SelectedItem["kind"]): string | undefined {
  if (route.kind === "document") {
    return route.item?.kind === kind ? route.item.id : undefined;
  }
  return route.kind === kind ? route.id : undefined;
}

interface SelectedItemLanding {
  candidates: readonly IDCandidate[] | undefined;
  id: string | undefined;
  rewrite: string | undefined;
}

function useSelectedItem(owner: MarginOwner, item: SelectedItem | undefined): SelectedItemLanding {
  const address = usePageAddress();
  const route = item === undefined ? undefined : itemReference(owner, item);
  const { prefix, resolution, route: answered } = useWholeRouteRead(route);
  const whole =
    item === undefined || answered === undefined ? undefined : itemId(answered, item.kind);
  const candidates = prefix === undefined ? undefined : ambiguousItems(resolution.error);
  if (item === undefined || whole === undefined || whole === item.id) {
    return { candidates, id: whole, rewrite: undefined };
  }
  return { candidates, id: whole, rewrite: addressWithParam(address, item.kind, whole) };
}

export function ArtifactDocument({
  artifact,
  askId,
  closeComparison,
  commentId,
  factsInHeader,
  firstTextTiming,
  onEditorHandle,
  onFirstText,
  highlightTerm,
  ItemMatches,
  isClosed,
  paragraphsActive = true,
  owner,
  onSettled,
  onToolbarChange,
  onVersionChange,
  requirementCoverage,
  showDiff,
  version,
}: OwnerProps & {
  artifact: Artifact;
  askId?: string;
  closeComparison?: ProofDocumentProps["closeComparison"];
  commentId?: string;
  factsInHeader?: boolean;
  firstTextTiming?: ProofDocumentProps["firstTextTiming"];
  onEditorHandle?: ProofDocumentProps["onEditorHandle"];
  onFirstText?: ProofDocumentProps["onFirstText"];
  highlightTerm?: string;
  isClosed: boolean;
  paragraphsActive?: boolean;
  showDiff: boolean;
  onSettled?: ProofDocumentProps["onSettled"];
  onToolbarChange?(toolbar: DocumentToolbar | undefined): void;
  onVersionChange: (version: number | null) => void;
  requirementCoverage?: ProofDocumentProps["requirementCoverage"];
  version: number | undefined;
}): ReactNode {
  const user = useQuery(whoAmIQuery());
  usePageReadsPending(user.isPending);
  const selected: SelectedItem | undefined =
    commentId === undefined
      ? askId === undefined
        ? undefined
        : { id: askId, kind: "ask" }
      : { id: commentId, kind: "comment" };
  const landing = useSelectedItem(owner, selected);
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

  if (
    ItemMatches !== undefined &&
    landing.candidates !== undefined &&
    selected !== undefined &&
    owner.kind === "issue"
  ) {
    return (
      <ItemMatches
        candidates={landing.candidates}
        route={{ id: selected.id, key: owner.key, kind: selected.kind }}
      />
    );
  }

  return (
    <DocumentParagraphsActive.Provider value={paragraphsActive}>
      {}
      {landing.rewrite === undefined ? null : <AddressRedirect to={landing.rewrite} />}
      <ProofDocument
        artifact={artifact}
        closeComparison={closeComparison}
        factsInHeader={factsInHeader}
        firstTextTiming={firstTextTiming}
        onEditorHandle={onEditorHandle}
        onFirstText={onFirstText}
        highlight={highlight}
        highlightTerm={highlightTerm}
        insertions="menus"
        isClosed={isClosed}
        onSettled={onSettled}
        onToolbarChange={onToolbarChange}
        owner={owner}
        showDiff={showDiff}
        undo="shared"
        key={artifact.id}
        onVersionChange={onVersionChange}
        requirementCoverage={requirementCoverage}
        user={user.data}
        version={version}
      />
    </DocumentParagraphsActive.Provider>
  );
}
