import { decodeBlockId } from "@legion/contracts/dispatch-block-ref";
import { isIdPrefix } from "@legion/contracts/dispatch-text-rules";
import type { PendingState } from "@legion/proof-editor/transport";
import { queryOptions, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Link, useLocation } from "react-router-dom";
import { api } from "../../api/client";
import { issueAsksQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { Artifact, AskWithTrees, AuthenticatedUser, Version } from "../../api/types";
import { TruncatedText } from "../../components/TruncatedText";
import { useTooltips } from "../../components/tooltips";
import { copyText } from "../../lib/clipboard";
import { badgeMed, pageFailedText, pageLabelChip, pagePaperBg } from "../../theme/classes";
import {
  dangerText,
  linkHoverText,
  linkText,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { versionsNewestFirst } from "../artifacts/ArtifactHeader";
import {
  ArtifactDropZone,
  ArtifactUploadRow,
  CLOSED_ISSUE_UPLOAD_REFUSAL,
  useArtifactUpload,
} from "../artifacts/ArtifactUpload";
import type { MarginOwner } from "../margin/useMarginItems";
import { blockFragment } from "../refs/block-reference";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { PlainText } from "../refs/plain-text";
import { buildDispatchReference, documentRoute } from "../refs/routes";
import { textSourceOf, uniquePrefixMatch } from "../refs/text-references";
import { useKeymap, useKeymapScope } from "../shell/keymap";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { ChangeView } from "./ChangeView";
import type { ConnectionState } from "./connection";
import type { EditorHandle } from "./editor";
import type { Highlight } from "./highlight";
import { LiveDocumentBody, type LiveDocumentStatus } from "./LiveDocumentBody";
import { NameVersionDialog } from "./NameVersionDialog";
import { refocusWhenSettled } from "./refocus-when-settled";
import { readLineText, useSpecMarks } from "./spec-marks";
import { type ServedAsk, servedAskOfBlock } from "./typed-block-drawing";
import { VersionView } from "./VersionView";

/**
 * The mark the drawn document carries once its editor has built every one of its blocks, which
 * the `<article>` below stamps.
 *
 * The build draws the document a batch of blocks at a time
 * (`@legion/proof-editor`'s `progressive-build.ts`), so a document already holding blocks says
 * nothing about a block it has not reached yet. A reader of the drawn document that has to tell
 * a block this document does not hold from one the build is still on its way to - the Inbox's
 * column, which falls back where the block it was opened at is not there
 * (`inbox/PaneDocument.tsx`) - waits for this mark before it decides.
 */
export const DOCUMENT_DRAWN_ATTRIBUTE = "data-document-drawn";

/** The one block of `root` whose id starts with `prefix`, or undefined where none does or two
 *  or more do (`uniquePrefixMatch`). The editor's own rendered blocks are the answer, the same
 *  `[data-block-id]` elements `focusBlock` looks a whole id up in, so a block link written short
 *  costs no read; a block the editor draws twice carries its id twice, which is that one block. */
function wholeBlockId(root: HTMLElement, prefix: string): string | undefined {
  const ids: string[] = [];
  for (const element of root.querySelectorAll<HTMLElement>("[data-block-id]")) {
    ids.push(element.getAttribute("data-block-id") ?? "");
  }
  return uniquePrefixMatch(ids, prefix);
}

const CONTROL_CHARACTERS = /\p{Cc}/gu;

/** The live document's text as the server reads it now. A read of it decides whether the editor
 * may connect: the server answers `409 DOC_SCHEMA` for a stored tree outside the Proof schema. */
export const liveTextQueryOptions = (artifactId: string) =>
  queryOptions({
    queryKey: ["artifact", artifactId, "text"],
    queryFn: () => api.getArtifactText(artifactId),
  });

/** The asks of the document `artifactId`'s owner, in every state: the issue's, under the key and
 * with the read the issue page takes them from (`issueAsksQuery`), or, where `issueKey` is null,
 * the document's own, as a project document's are. A rendered ask block reads who asked from
 * these, and the server's read of its ask (`servedAskOfBlock`). The issue's read answers rows that
 * carry more than an ask, so the options take either read's key and fetch and read both as asks
 * with their display trees (`AskWithTrees`), which the open decision's question draws from. */
export const ownerAsksQueryOptions = (artifactId: string, issueKey: string | null) => {
  const { queryKey, queryFn } =
    issueKey === null
      ? {
          queryKey: ["artifact", artifactId, "asks"],
          queryFn: () => api.listArtifactAsks(artifactId),
        }
      : issueAsksQuery(issueKey);
  return queryOptions<AskWithTrees[], Error, AskWithTrees[], string[]>({ queryKey, queryFn });
};

/** The document chrome reports its state upward so an issue can place its controls in the active
 * Spec tab row. Project document pages retain their artifact-header toolbar. */
export interface DocumentToolbar {
  connection: ConnectionState;
  pending: PendingState | undefined;
  isNamingVersion: boolean;
  requestNamedVersion(): void;
  copyBlockLink(): Promise<boolean>;
  versions: Version[];
}

export interface ProofDocumentProps {
  /** A thread drawn inside the document column, directly below the block it is anchored to, and
   *  the document mark whose quote is highlighted while it is shown: what the Inbox's reading
   *  pane does with the comment thread it selected (`surface="pane"`). The thread reaches the
   *  block through a node view's slot, never injected DOM (`installTypedBlocks`), so it is drawn
   *  only once the editor has drawn that block; a `blockId` the document does not hold draws
   *  nothing, which is what the pane falls back from. Changing the block reopens the editor, so a
   *  host that follows a selection settles it first, as the pane does. */
  anchoredThread?: {
    readonly blockId: string;
    readonly children: ReactNode;
    readonly markId: string | null;
  };
  artifact: Artifact;
  highlight: Highlight | undefined;
  highlightTerm?: string;
  isClosed: boolean;
  owner: MarginOwner;
  showDiff: boolean;
  /** Called beside the document's own refresh once the server has recorded an answer written in
   *  one of its decision blocks, so a host that selected the question learns it was answered. */
  onAskAnswered?(askId: string): void;
  /** Called with the editor's view as the document constructs it, before its build draws a
   *  block: a host that acts on the view itself - a row of an issue's outline holds every edit
   *  of it to the row's own block (`issue-page/node-caret.ts`) - takes it here, so its hold
   *  stands from the first batch the build draws, which takes the reader's edits
   *  (`@legion/proof-editor`'s `beforeBuild`). */
  onEditorConstructed?(editor: Pick<EditorHandle, "view">): void;
  /** Called with this document's live editor once its build has drawn the document into it -
   *  the same view `onEditorConstructed` was given - and with `undefined` as it tears that
   *  editor down. */
  onEditorHandle?(handle: EditorHandle | undefined): void;
  onToolbarChange?(toolbar: DocumentToolbar | undefined): void;
  /** Called in `pane` only, with the server's reason, when the document cannot be opened: a tree
   *  outside the Proof schema, a history that cannot load, or any other failed admission. The
   *  page offers a repair or a rebuild for those; a column beside a list offers neither, so it
   *  tells its host, which shows the question's card instead. */
  onUnavailable?(reason: string): void;
  onVersionChange(version: number | null): void;
  /** Where this document is drawn. `page` (default) is the document's own page, which claims the
   *  page-level singletons: the margin's document registration, the `document` keymap scope, the
   *  `dispatch-search` highlight registry, the Open-decisions navigator, the version toolbar and
   *  the block link in `window.location.hash`. `pane` is a reading column beside something else
   *  (the Inbox's), which claims none of them, publishes no presence and takes no edits; its
   *  decision blocks still host their answer form. Fixed for the life of a mount. */
  surface?: "page" | "pane";
  user: AuthenticatedUser;
  version?: number;
}

export function ProofDocument({
  anchoredThread,
  artifact,
  highlight,
  highlightTerm = "",
  isClosed,
  owner,
  onAskAnswered,
  onEditorConstructed,
  onEditorHandle,
  onToolbarChange,
  onUnavailable,
  onVersionChange,
  showDiff,
  surface = "page",
  user,
  version,
}: ProofDocumentProps): ReactNode {
  const editorRef = useRef<EditorHandle | undefined>(undefined);
  // The dispose of the latest focus's re-run after the diagrams draw (`focusInEditor`).
  const disposeRefocusRef = useRef<(() => void) | undefined>(undefined);
  const onEditorHandleRef = useRef(onEditorHandle);
  onEditorHandleRef.current = onEditorHandle;
  const onBodyEditorHandle = useCallback((handle: EditorHandle | undefined) => {
    editorRef.current = handle;
    onEditorHandleRef.current?.(handle);
  }, []);
  const [{ admission, connection, loadError, pending, schemaReadOnly }, setLiveState] =
    useState<LiveDocumentStatus>({
      admission: undefined,
      connection: "connecting",
      loadError: undefined,
      pending: undefined,
      schemaReadOnly: false,
    });
  /** Why the closed document's last Comment opened no composer, for the reader. */
  const [quoteRefusal, setQuoteRefusal] = useState<string | undefined>(undefined);
  const [openDecisionIndex, setOpenDecisionIndex] = useState(0);
  const queryClient = useQueryClient();
  // Where a `#id` in this document's text resolves: this document, whose question blocks
  // declare the asks it names (`refs.ScopeOf` of a document version is the document).
  const textSource = useMemo(
    () => textSourceOf("artifact", artifact.id, artifact.issue_key),
    [artifact.id, artifact.issue_key]
  );
  // The address's fragment as the dashboard's own navigation leaves it: a click on a link to a
  // block of this document changes it in place, firing no event of the browser's own.
  const { hash: routedHash } = useLocation();
  const documentRef = buildDispatchReference(documentRoute(artifact));
  const tooltips = useTooltips();
  // Inside `NoTooltips` each colour the document's own lines and controls draw is one of the new
  // issue page's: a refusal is its failed red, a reading of the document its muted words, a
  // count its label chip, the open decision a link in the ink, and a control its header
  // control's rule and muted words on the paper. What the editor, the decision blocks and the
  // references draw is theirs.
  const failedText = tooltips ? dangerText : pageFailedText;
  const countChip = tooltips ? `${badgeMed.bg} ${badgeMed.text}` : pageLabelChip;
  const controlOnPage = `${pageLineBorder} ${pagePaperBg} ${pageMutedText}`;
  const artifactQuery = useQuery({
    queryKey: ["artifact", artifact.id],
    queryFn: () => api.getArtifact(artifact.id),
  });
  const liveTextQuery = useQuery(liveTextQueryOptions(artifact.id));
  // The repair replaces this document, so it uploads under the document's own name whatever the
  // picked file is called; a closed issue takes none.
  const repairUpload = useArtifactUpload(
    owner.kind === "issue" ? { issue: owner.key } : { project: owner.project },
    { name: artifact.name, refusal: isClosed ? CLOSED_ISSUE_UPLOAD_REFUSAL : null }
  );
  /** The document's own page, as against the Inbox's reading column: the page claims the
   *  page-level singletons (the keymap scope, the margin, the search highlights and the
   *  toolbar), takes edits, and offers the repair and rebuild prompts. `surface` is fixed for
   *  the life of a mount, so every effect below lists this and none is rebuilt for it. */
  const page = surface === "page";
  const repairError = page && admission?.kind === "repair" ? admission : undefined;
  const rebuildError = page && admission?.kind === "rebuild" ? admission : undefined;
  // Content this build cannot read yet. The page says so and reads again; a reading column says
  // nothing of it, since it has already reported the block upward and its host shows the
  // question's own card instead.
  const newerContent = page && admission?.kind === "newer";
  // An admission the page explains in place of the editor: the repair and rebuild offers, and the
  // newer-content note.
  const admissionHidesEditor =
    repairError !== undefined || rebuildError !== undefined || newerContent;
  const shownLoadError = admission?.kind === "failed" ? admission.message : loadError;
  const versionQuery = useQuery({
    enabled: version !== undefined,
    queryKey: ["artifact", artifact.id, "version", version],
    queryFn: () => api.getArtifactVersion(artifact.id, version ?? 0),
  });
  const asksQuery = useQuery(
    ownerAsksQueryOptions(artifact.id, owner.kind === "issue" ? owner.key : null)
  );
  /** Every ask indexed from a typed block of this document, in every state — the rendered blocks
   * read who asked from these, and an answered block still names its asker. */
  const blockAsks = useMemo(
    () =>
      (asksQuery.data ?? []).filter(
        (ask) => typeof ask.block_id === "string" && ask.block_artifact?.id === artifact.id
      ),
    [asksQuery.data, artifact.id]
  );
  // The server's read of the ask the block `blockId` shows (`servedAskOfBlock`).
  const servedAsk = (blockId: string): ServedAsk | undefined =>
    servedAskOfBlock(
      asksQuery.data ?? [],
      liveTextQuery.data,
      artifact.id,
      blockId,
      owner.kind === "issue" ? undefined : owner.project
    );
  const [isNameDialogOpen, setIsNameDialogOpen] = useState(false);
  // Naming a version is the name dialog's form, which shows a refusal itself; a rebuild shows
  // its own beside its button.
  const nameVersion = useKeyedWrite({
    // `write` comes first: `onSuccess` reads its answer.
    write: (summary: string, bounds) => api.createArtifactVersion(artifact.id, { summary }, bounds),
    method: "POST",
    inline: true,
    label: () => `New version of ${artifact.name}`,
    onSuccess: (created) => {
      // Made either way, so the dialog closes and a second press names nothing twice; with no
      // answer to give, the store has read the document again.
      setIsNameDialogOpen(false);
      if (created === null) return;
      // Over any read of the document still out: asked before the version was made, it would
      // take the version back off the list (`replaceQueryData`).
      replaceQueryData<Artifact>(queryClient, ["artifact", artifact.id], (current) => {
        const source = current ?? artifact;
        return {
          ...source,
          versions: [
            ...(source.versions ?? []).filter(({ number }) => number !== created.number),
            created,
          ],
        };
      });
      onVersionChange(created.number);
    },
  });
  const rebuild = useKeyedWrite({
    inline: true,
    label: () => `Rebuild of ${artifact.name}`,
    onSuccess: () => {
      const reread = queryClient.invalidateQueries({ queryKey: ["artifact", artifact.id] });
      // Outside `NoTooltips` the rebuild stops pending as it lands and the document's reads go on
      // after it, as on `main`. Inside, `onSuccess` returns them, which TanStack Query awaits
      // before the rebuild stops pending: Rebuild stays refused, and keeps the focus, until the
      // rebuilt document is read, and a text read that succeeds then takes the offer off the page.
      if (tooltips) return;
      return reread;
    },
    method: "POST",
    write: (_variables, bounds) => api.rebuildArtifact(artifact.id, undefined, bounds),
  });
  const liveMarkdown = liveTextQuery.data?.markdown ?? "";
  const versionMarkdown =
    versionQuery.data !== undefined && "markdown" in versionQuery.data
      ? versionQuery.data.markdown
      : undefined;
  const versions = useMemo(
    () => versionsNewestFirst(artifactQuery.data?.versions ?? artifact.versions),
    [artifactQuery.data?.versions, artifact.versions]
  );
  // An issue's live spec on its own page marks the blocks its decisions and the person's last
  // read call out, and records what it shows as read.
  const specMarks = useSpecMarks({
    artifact,
    enabled: page && version === undefined && artifact.primary && owner.kind === "issue",
    issueKey: owner.kind === "issue" ? owner.key : "",
    shownVersion: versions[0]?.number,
  });

  const requestNamedVersion = useCallback(() => {
    setIsNameDialogOpen(true);
  }, []);
  // The answer itself goes through the shared ask card; the document's own reads (text, blocks,
  // versions) refresh once it lands, since the server's ask node now holds the outcome the block
  // shows and the answer writes one version, which changes only the block's server-owned
  // attributes when the answer is that version's whole change (the server's
  // changesAskAttributesAlone: text a person was editing in the browser can settle into the same
  // version), and a host that selected the question hears of its answer too.
  const blockAnswered = useCallback(
    (askId: string) => {
      void queryClient.invalidateQueries({ queryKey: ["artifact", artifact.id] });
      onAskAnswered?.(askId);
    },
    [queryClient, artifact.id, onAskAnswered]
  );
  const openBlockAsks = useMemo(
    () =>
      blockAsks
        .filter((ask) => ask.state === "open")
        .map((ask) => ({
          ...ask,
          question: ask.question.replace(CONTROL_CHARACTERS, ""),
        })),
    [blockAsks]
  );

  const copyBlockLink = useCallback(async (): Promise<boolean> => {
    const blockId = editorRef.current?.blockIdAtSelection();
    if (blockId === null || blockId === undefined) {
      return false;
    }
    return copyText(
      `${window.location.origin}${window.location.pathname}${blockFragment(blockId)}`
    );
  }, []);
  const cancelEditorFocus = useCallback(() => {
    disposeRefocusRef.current?.();
    disposeRefocusRef.current = undefined;
  }, []);
  // Every focus in the live editor - a block link, the margin's mark and block focus, a reader's
  // click to a block - runs `focus` now, and `refocus` again in the frame after each move of the
  // drawing around its target, until the reader moves on or the limit passes
  // (`refocusWhenSettled`): the page's mermaid diagrams, and this editor's own blocks, whose
  // hosted cards and pictures draw after it opened and push a target below them down. The
  // editor's drawn root is what grows, so it is what is watched. One watch runs at a time: a
  // newer focus drops an older one's, and so does the editor unbinding.
  const focusInEditor = useCallback(
    (focus: () => void, refocus: () => void = focus) => {
      cancelEditorFocus();
      focus();
      disposeRefocusRef.current = refocusWhenSettled(refocus, editorRef.current?.view.dom);
    },
    [cancelEditorFocus]
  );
  // The fragment the block focus last followed, which the focus of a short id rewrites to the
  // whole block's: an address this document wrote itself is no change for it to follow again.
  const followedHashRef = useRef<string | undefined>(undefined);
  // The block the address names, focused in `handle`: a `#b-` hash names a block of the
  // document the reader is on, written whole or short, and an id written short names the one
  // block of this document it starts. A hash naming no block of it focuses nothing.
  const followBlockHash = useCallback(
    (handle: EditorHandle) => {
      const blockLink = window.location.hash;
      if (!blockLink.startsWith("#b-") || blockLink === followedHashRef.current) {
        return;
      }
      followedHashRef.current = blockLink;
      const linkedBlockId = decodeBlockId(blockLink.slice(3));
      if (linkedBlockId === undefined) {
        return;
      }
      // The hash the address holds: the one the reader followed until a short id resolves, the
      // whole block's from then on.
      let linkHash = blockLink;
      const focusLinked = () => {
        // An id written short names the one block of this document it starts; a whole id is
        // the block's own, with nothing to resolve and no read to make.
        const whole = isIdPrefix(linkedBlockId)
          ? wholeBlockId(handle.view.dom, linkedBlockId)
          : linkedBlockId;
        if (whole === undefined) {
          return;
        }
        if (whole !== linkedBlockId) {
          // The address carries the whole id from here on, so one copied off the page names
          // the block outright; replacing it leaves no history entry behind, as the rewrite
          // of an item address does.
          linkHash = blockFragment(whole);
          followedHashRef.current = linkHash;
          window.history.replaceState(null, "", linkHash);
        }
        handle.focusBlock(whole);
      };
      // The re-run lands only while the hash still names this block.
      focusInEditor(focusLinked, () => {
        if (window.location.hash === linkHash) focusLinked();
      });
    },
    [focusInEditor]
  );
  const followBlockHashOnBind = useCallback(
    (handle: EditorHandle) => {
      // A newly bound editor draws its blocks again, including the one the address names.
      followedHashRef.current = undefined;
      followBlockHash(handle);
    },
    [followBlockHash]
  );
  // A `#id` names a question of the text's own document, so a reader who follows one from the
  // margin, or any other `#b-` link of the document already open, stays on this page: the
  // editor is bound already and binds no second time. The focus follows the address instead -
  // the dashboard's own navigation, which changes the hash with no event of its own
  // (`routedHash`), and an assignment to `location.hash`, which fires one.
  useEffect(() => {
    if (!page) {
      return;
    }
    const follow = () => {
      const handle = editorRef.current;
      if (handle !== undefined) {
        followBlockHash(handle);
      }
    };
    // A fragment the dashboard navigated to is a change with no event of its own; the address
    // the browser holds is what `follow` then reads.
    if (routedHash !== "") {
      follow();
    }
    window.addEventListener("hashchange", follow);
    return () => window.removeEventListener("hashchange", follow);
  }, [followBlockHash, page, routedHash]);
  // Google Docs' chord for the selection bar's Comment button, on the button's own path. It is
  // offered while this editor has focus, holds a selection and takes edits; anywhere else - a
  // comment composer, an ask card's field, a read-only or historical document, which cannot hold
  // focus - the chord does nothing. `inEditable` because the editor is where it is pressed. A
  // document is its own scope, since the issue page and a project's document page both render
  // one. A pane pushes no scope and registers no binding: the scope stack belongs to the page the
  // reader is on, and a pane's editor takes no edits, so it would never offer Comment.
  useKeymapScope(page ? "document" : null);
  useKeymap(
    "document",
    page
      ? [
          {
            effect: "moves the reader",
            id: "comment-on-selection",
            inEditable: true,
            keys: "$mod+Alt+m",
            label: "Comment on selection",
            run: () => editorRef.current?.commentOnSelection(),
            when: () => {
              const view = editorRef.current?.view;
              return view?.editable === true && view.hasFocus() && !view.state.selection.empty;
            },
          },
        ]
      : []
  );
  useEffect(() => {
    setOpenDecisionIndex((current) => Math.min(current, Math.max(openBlockAsks.length - 1, 0)));
  }, [openBlockAsks.length]);

  const openDecision = openBlockAsks[Math.min(openDecisionIndex, openBlockAsks.length - 1)];

  // A pane reports no toolbar: the version controls, the connection dot and the block-link copy
  // belong to the page the document is the page of, never to a column beside a list.
  useEffect(() => {
    if (!page) {
      return;
    }
    onToolbarChange?.({
      connection,
      pending,
      copyBlockLink,
      isNamingVersion: nameVersion.isPending,
      requestNamedVersion,
      versions,
    });
  }, [
    connection,
    pending,
    copyBlockLink,
    nameVersion.isPending,
    onToolbarChange,
    page,
    requestNamedVersion,
    versions,
  ]);

  // Separate from the reporting effect above (whose cleanup would otherwise fire — and
  // transiently clear the parent's toolbar — on every dependency change, not just on unmount).
  // This one's only job is telling the parent there is no longer a toolbar to show once this
  // artifact's instance is gone, so switching documents can't leave the header holding a stale
  // `requestNamedVersion` that would name a version on the artifact the user navigated away from.
  useEffect(() => {
    if (!page) {
      return;
    }
    return () => onToolbarChange?.(undefined);
  }, [onToolbarChange, page]);

  useEffect(() => {
    setQuoteRefusal(undefined);
  }, [isClosed, page]);

  return (
    <section aria-label="Document editor" className="space-y-4">
      <NameVersionDialog
        error={nameVersion.error}
        onClose={() => {
          nameVersion.reset();
          setIsNameDialogOpen(false);
        }}
        onSave={(summary) => nameVersion.mutate(summary)}
        open={isNameDialogOpen}
        saving={nameVersion.isPending}
      />
      {nameVersion.unanswered === undefined ? null : (
        <LandedWithoutAnswer what={`The version “${nameVersion.unanswered.variables}”`} />
      )}
      {isClosed ? <p>This issue is closed. Its document is read-only.</p> : null}
      {newerContent ? (
        <p role="status">
          This document holds content this version of Dispatch cannot show yet. It reloads in a
          minute.
        </p>
      ) : null}
      {quoteRefusal === undefined ? null : <p role="status">{quoteRefusal}</p>}
      {repairError === undefined ? null : (
        <div className="space-y-3" role="alert">
          <p className={failedText}>{repairError.message}</p>
          <p>Upload markdown to replace and repair this document.</p>
          <ArtifactDropZone upload={repairUpload}>
            <ArtifactUploadRow upload={repairUpload} />
          </ArtifactDropZone>
        </div>
      )}
      {rebuildError === undefined ? null : (
        <div className="space-y-3" role="alert">
          <p className={failedText}>{rebuildError.message}</p>
          <p>
            Rebuilding discards the unreadable document history and restores its latest saved
            version.
          </p>
          <button
            // Inside `NoTooltips` the button keeps its focus while it rebuilds: it is
            // `aria-disabled` then, in place of `disabled`, and a press does nothing. Outside it
            // is `disabled` while it rebuilds, as on `main`.
            aria-disabled={(!tooltips && rebuild.isPending) || undefined}
            className={`min-h-11 rounded-lg border px-3 py-2 text-sm font-medium ${tooltips ? `${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}` : controlOnPage}`}
            disabled={tooltips && rebuild.isPending}
            onClick={() => {
              if (rebuild.isPending) return;
              if (
                window.confirm(
                  "Rebuild this document from its latest version? This discards its unreadable history."
                )
              ) {
                rebuild.mutate();
              }
            }}
            type="button"
          >
            {rebuild.isPending ? "Rebuilding…" : "Rebuild from the latest version"}
          </button>
          {rebuild.isError ? (
            <p className={failedText}>
              {/* A rebuild the reader stopped may have been made, and the button above is a
                  press of its own, under a key of its own. */}
              {rebuild.error instanceof SendStoppedError
                ? stoppedWriteNote(`the rebuild of ${artifact.name}`, "made", {
                    anew: "Rebuilding again sends a new rebuild.",
                  })
                : rebuild.error instanceof Error
                  ? rebuild.error.message
                  : "Could not rebuild this document."}
            </p>
          ) : null}
        </div>
      )}
      {/* The server admits a socket read-only for a closed issue as it does for a page the
          fleet's schema numbers do not admit, so the admission alone cannot say whether a reload
          would help. The close state the page holds now decides: while the issue is open, a
          reload opens a new socket the server admits on the issue as it stands, so a reload makes
          the document editable again. A closed issue shows its own line above instead, and a
          socket that is not connected shows nothing: its reconnect's admission decides. */}
      {schemaReadOnly && !isClosed && connection === "connected" ? <p>Reload to edit.</p> : null}
      {/* The Open-decisions navigator walks the page's own document; a pane leaves it to the
          list beside it. Inside `NoTooltips` no title gives back what an ellipsis cut, and the
          question is a value, so it breaks anywhere and the row grows to hold it. */}
      {page && version === undefined && openDecision !== undefined ? (
        <nav
          aria-label="Open decisions"
          className={`flex min-h-11 items-center gap-2 ${tooltips ? "md:h-7 md:min-h-0" : "md:min-h-7"}`}
        >
          <span
            className={`inline-flex h-6 shrink-0 items-center rounded-full px-2 text-xs font-semibold ${countChip}`}
          >
            {openBlockAsks.length === 1
              ? "1 open decision"
              : `${openBlockAsks.length} open decisions`}
          </span>
          {/* A link's words and its `title` hold no markup, so the question is read as its plain
              words: the reading list's `document-open-decision` (`DISPATCH_READING_SURFACES`).
              The question is an ask block of this document, so a `#id` in it names a question
              of this document. */}
          <PlainText
            markdown={openDecision.question}
            source={textSource}
            surface="document-open-decision"
            tree={openDecision.question_tree}
          >
            {(question) => (
              <a
                className={`block min-w-0 max-w-[90ch] ${tooltips ? "truncate" : "[overflow-wrap:anywhere]"} text-sm font-medium underline ${tooltips ? `${linkText} ${linkHoverText}` : pageInkText}`}
                href={blockFragment(openDecision.block_id ?? "")}
                onClick={(event) => {
                  event.preventDefault();
                  const blockID = openDecision.block_id;
                  if (blockID === undefined || blockID === null) {
                    return;
                  }
                  window.location.hash = blockFragment(blockID);
                  focusInEditor(() => editorRef.current?.focusBlock(blockID));
                }}
                // Until the engine has answered, the question as written, so the link is never
                // left with no words: the reading list's `document-open-decision`.
                title={tooltips ? (question ?? openDecision.question) : undefined}
              >
                {tooltips ? (
                  // The same load state: the reading list's `document-open-decision`.
                  <TruncatedText>{question ?? openDecision.question}</TruncatedText>
                ) : (
                  // The same, uncut: the reading list's `document-open-decision`.
                  (question ?? openDecision.question)
                )}
              </a>
            )}
          </PlainText>
          {openBlockAsks.length > 1 ? (
            <button
              aria-label="Next open decision"
              className={`ml-auto flex min-h-11 min-w-11 items-center justify-center rounded-full md:min-h-7 md:min-w-7 ${tooltips ? `${secondaryButtonBorder} ${secondaryButtonHoverBorder} ${secondaryButtonText}` : controlOnPage}`}
              onClick={() =>
                setOpenDecisionIndex((current) => (current + 1) % openBlockAsks.length)
              }
              type="button"
            >
              <svg aria-hidden="true" className="h-3 w-3" fill="none" viewBox="0 0 16 16">
                <path d="m6 3 5 5-5 5" stroke="currentColor" strokeWidth="1.5" />
              </svg>
            </button>
          ) : null}
        </nav>
      ) : null}
      {specMarks.changed === undefined ? null : (
        <p className={`text-sm ${tooltips ? textSecondaryOnCanvas : pageMutedText}`} role="status">
          {readLineText(specMarks.changed)}
        </p>
      )}
      {shownLoadError === undefined || admissionHidesEditor ? null : (
        <p className={failedText} role="alert">
          This document could not load: {shownLoadError}
        </p>
      )}
      <LiveDocumentBody
        anchoredThread={anchoredThread}
        artifactId={artifact.id}
        blockAsks={blockAsks}
        blockMarks={specMarks.marks}
        cancelEditorFocus={cancelEditorFocus}
        countChip={countChip}
        documentRef={documentRef}
        focusInEditor={focusInEditor}
        highlightTerm={highlightTerm}
        isClosed={isClosed}
        login={user.login}
        onAskAnswered={blockAnswered}
        onEditorConstructed={onEditorConstructed}
        onEditorHandle={onBodyEditorHandle}
        onFollowBlockHash={followBlockHashOnBind}
        onLiveState={setLiveState}
        onQuoteRefused={setQuoteRefusal}
        onUnavailable={onUnavailable}
        owner={owner}
        page={page}
        pastVersion={version !== undefined}
        servedAsk={servedAsk}
        textSource={textSource}
      />
      {version === undefined ? null : versionQuery.isError ? (
        <section aria-label={`Document version ${version}`} className="space-y-3">
          <p>
            No version {version} of {artifact.name}.
          </p>
          <Link
            to={
              owner.kind === "document"
                ? buildProjectPath({
                    kind: "document",
                    project: owner.project,
                    slug: owner.slug,
                  })
                : artifact.primary
                  ? buildIssuePath({ key: owner.key, kind: "spec" })
                  : buildIssuePath({
                      key: owner.key,
                      kind: "artifact",
                      slug: artifact.slug,
                    })
            }
          >
            View current version
          </Link>
        </section>
      ) : versionMarkdown === undefined ? (
        <p>Loading version…</p>
      ) : showDiff ? (
        // The exact characters a change swaps: the reading list's `change-view-diff`.
        <ChangeView after={liveMarkdown} before={versionMarkdown} />
      ) : (
        <div data-testid="version-view">
          <VersionView
            artifactId={artifact.id}
            asks={blockAsks}
            createdAt={versions.find((item) => item.number === version)?.created_at}
            highlight={highlight}
            issueKey={artifact.issue_key}
            owner={owner.kind === "document" ? owner : undefined}
            servedAsk={servedAsk}
            version={version}
          />
        </div>
      )}
    </section>
  );
}
