import { decodeBlockId } from "@legion/contracts/dispatch-block-ref";
import { isIdPrefix } from "@legion/contracts/dispatch-text-rules";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useLocation } from "react-router-dom";
import { api } from "../../api/client";
import { replaceQueryData } from "../../api/query-client";
import type { Artifact, AuthenticatedUser, RequirementCoverage, Version } from "../../api/types";
import { useTooltips } from "../../components/tooltips";
import type { EventFreshness } from "../../hooks/useIsHuman";
import { copyText } from "../../lib/clipboard";
import { pageMutedText, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { versionsNewestFirst } from "../artifacts/ArtifactHeader";
import type { AskAnswered } from "../ask-body/ask-writes";
import { KeptEditsPanel } from "../kept-edits/KeptEdits";
import { recordShownDocument } from "../kept-edits/kept-rows";
import type { MarginOwner } from "../margin/useMarginItems";
import { blockFragment } from "../refs/block-reference";
import { buildDispatchReference, documentRoute } from "../refs/routes";
import { textSourceOf, uniquePrefixMatch } from "../refs/text-references";
import { useKeymap, useKeymapScope } from "../shell/keymap";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { BLOCK_ID_ATTRIBUTE, BLOCK_ID_SELECTOR } from "./block-id";
import type { ConnectionState, PendingReports } from "./connection";
import { documentPlace } from "./document-define";
import {
  artifactQueryOptions,
  blockAsksOf,
  liveTextQueryOptions,
  ownerAsksQueryOptions,
} from "./document-queries";
import type { EditorHandle, EditorOptions } from "./editor";
import type { Highlight } from "./highlight";
import { LiveDocumentBody, type LiveDocumentStatus } from "./LiveDocumentBody";
import { NameVersionDialog } from "./NameVersionDialog";
import { DocumentRebuildPanel } from "./panels/DocumentRebuildPanel";
import { DocumentRepairPanel } from "./panels/DocumentRepairPanel";
import { DocumentVersionPanel } from "./panels/DocumentVersionPanel";
import { OpenDecisionsBar } from "./panels/OpenDecisionsBar";
import { failedTextClass } from "./panels/panel-classes";
import { refocusWhenSettled } from "./refocus-when-settled";
import { readLineText, useSpecMarks } from "./spec-marks";
import { type ServedAsk, servedAskOfBlock, type TypedBlockNames } from "./typed-block-drawing";

/** The one block of `root` whose id starts with `prefix`, or undefined where none does or two
 *  or more do (`uniquePrefixMatch`). The editor's own rendered blocks are the answer, the same
 *  `[data-block-id]` elements `focusBlock` looks a whole id up in, so a block link written short
 *  costs no read; a block the editor draws twice carries its id twice, which is that one block. */
function wholeBlockId(root: HTMLElement, prefix: string): string | undefined {
  const ids: string[] = [];
  for (const element of root.querySelectorAll<HTMLElement>(BLOCK_ID_SELECTOR)) {
    ids.push(element.getAttribute(BLOCK_ID_ATTRIBUTE) ?? "");
  }
  return uniquePrefixMatch(ids, prefix);
}

const CONTROL_CHARACTERS = /\p{Cc}/gu;

const artifactVersions = (artifact: Artifact) => artifact.versions;

/** The document chrome reports its state upward so an issue can place its controls in the active
 * Spec tab row. Project document pages retain their artifact-header toolbar. */
export interface DocumentToolbar {
  /** The document the toolbar is of, whose kept rows its connection dot links to. */
  artifactId: string;
  connection: ConnectionState | undefined;
  /** Read and subscribe at the indicator; a report alone does not republish this toolbar. */
  pending: PendingReports | undefined;
  isNamingVersion: boolean;
  requestNamedVersion(): void;
  copyBlockLink(): Promise<boolean>;
  versions: Version[];
}

export interface ProofDocumentProps {
  artifact: Artifact;
  /** The host's freshness for decision and card reads; otherwise the app's defaults. */
  freshness?: EventFreshness;
  highlight: Highlight | undefined;
  highlightTerm?: string;
  /** The block whose ask card the host draws outside this document. */
  hostedBlockId?: string;
  /** Enables the insert and table menus, and uploads files into this document. */
  insertMenus?: boolean;
  isClosed: boolean;
  owner: MarginOwner;
  showDiff: boolean;
  /** Called beside the document's own refresh once the server has recorded an answer written in
   *  one of its decision blocks, so a host that selected the question learns it was answered. */
  onAskAnswered?: AskAnswered;
  /** Called with this document's live editor and the whole id of the block each time the focus of
   *  a block link (`#b-…`) reaches it, once the editor is built: again while the drawing settles,
   *  as long as the address still names that block. A host takes the focus inside the block
   *  here. */
  onBlockLanded?(handle: EditorHandle, blockId: string): void;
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
  onVersionChange(version: number | null): void;
  /** The live spec's coverage read, whose marks each requirement block carries in the slots of
   *  its own node view (`requirement-marks.tsx`): `requirements` is `undefined` while the read is
   *  out and after it failed, and then no block draws a mark. The Spec panel alone passes it.
   *  Passing it at all is what gives the editor's requirement blocks their slots, so it is fixed
   *  for the life of a mount: a new read redraws the marks and builds no new editor. Nothing is
   *  drawn while a `version` is shown. */
  requirementCoverage?: {
    readonly requirements: readonly RequirementCoverage[] | undefined;
  };
  /** Labels for a saved version's typed blocks (`VersionViewProps.typedBlockNames`).
   *  Without this prop, the schema's tokens are drawn. A live editor takes its labels through
   *  its runtime (`nameTypedBlocks`). */
  typedBlockNames?: TypedBlockNames;
  /** Which history the editor's Undo and Redo take the reader's edits back from
   *  (`@legion/proof-editor`'s `undo`): `shared` (default), this reader's changes to the room's
   *  document, or `local`, the editor's own history. Fixed for the life of a mount. */
  undo?: EditorOptions["undo"];
  user: AuthenticatedUser;
  version?: number;
}

export function ProofDocument({
  artifact,
  freshness,
  highlight,
  highlightTerm = "",
  hostedBlockId,
  insertMenus = false,
  isClosed,
  owner,
  onAskAnswered,
  onBlockLanded,
  onEditorConstructed,
  onEditorHandle,
  onToolbarChange,
  onVersionChange,
  requirementCoverage,
  showDiff,
  typedBlockNames,
  undo = "shared",
  user,
  version,
}: ProofDocumentProps): ReactNode {
  const editorRef = useRef<EditorHandle | undefined>(undefined);
  // The dispose of the latest focus's re-run after the diagrams draw (`focusInEditor`).
  const disposeRefocusRef = useRef<(() => void) | undefined>(undefined);
  const onEditorHandleRef = useRef(onEditorHandle);
  onEditorHandleRef.current = onEditorHandle;
  const onBlockLandedRef = useRef(onBlockLanded);
  onBlockLandedRef.current = onBlockLanded;
  const onBodyEditorHandle = useCallback((handle: EditorHandle | undefined) => {
    editorRef.current = handle;
    onEditorHandleRef.current?.(handle);
  }, []);
  // A past-version address opens no room. Once opened, keep the room and its unsent edits.
  const [hasShownCurrent, setHasShownCurrent] = useState(version === undefined);
  if (version === undefined && !hasShownCurrent) setHasShownCurrent(true);
  const [liveState, setLiveState] = useState<LiveDocumentStatus>();
  const { admission, connection, loadError, pending, schemaReadOnly } = liveState ?? {};
  /** Why the closed document's last Comment opened no composer, for the reader. */
  const [quoteRefusal, setQuoteRefusal] = useState<string | undefined>(undefined);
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
  const failedText = failedTextClass(tooltips);
  const artifactQuery = useQuery({
    ...artifactQueryOptions(artifact.id),
    select: artifactVersions,
  });
  const roomSuppliesText = version === undefined && liveState?.roomSuppliesText === true;
  const liveTextOptions = liveTextQueryOptions(artifact.id);
  const liveTextQuery = useQuery({
    ...liveTextOptions,
    meta: { roomSuppliesText },
    refetchOnWindowFocus: roomSuppliesText ? false : undefined,
  });
  // A diff or a newly rendered ask can need the text after a version left the cache stale.
  useEffect(() => {
    if (roomSuppliesText) return;
    const queryKey = liveTextQueryOptions(artifact.id).queryKey;
    if (queryClient.getQueryState(queryKey)?.isInvalidated) {
      void queryClient.refetchQueries({ exact: true, queryKey }, { cancelRefetch: false });
    }
  }, [artifact.id, queryClient, roomSuppliesText]);
  const repairError = admission?.kind === "repair" ? admission : undefined;
  const rebuildError = admission?.kind === "rebuild" ? admission : undefined;
  const newerContent = admission?.kind === "newer";
  // A document that is gone or deleted (`isDocumentRemoved`, `isArtifactDeleted`), where the page
  // shows the edits this browser kept of it in place of the editor.
  const removedAdmission =
    admission?.kind === "removed" || admission?.kind === "deleted"
      ? { kind: admission.kind, message: admission.message }
      : undefined;
  // An admission the page explains in place of the editor: the repair and rebuild offers, the
  // newer-content note, and a document that is gone or deleted.
  const admissionHidesEditor =
    repairError !== undefined ||
    rebuildError !== undefined ||
    newerContent ||
    removedAdmission !== undefined;
  const shownLoadError = admission?.kind === "failed" ? admission.message : loadError;
  // The past version on screen, read as `VersionView` reads it, with its anchor marks and under
  // its key, so the two share one read.
  const versionQuery = useQuery({
    enabled: version !== undefined,
    queryKey: ["artifact", artifact.id, "version", version, "marks"],
    queryFn: () => api.getArtifactVersion(artifact.id, version ?? 0, { marks: true }),
  });
  const asksQuery = useQuery(
    ownerAsksQueryOptions(artifact.id, owner.kind === "issue" ? owner.key : null)
  );
  /** Every ask indexed from a typed block of this document, in every state — the rendered blocks
   * read who asked from these, and an answered block still names its asker. */
  const blockAsks = useMemo(
    () => blockAsksOf(asksQuery.data, artifact.id),
    [asksQuery.data, artifact.id]
  );
  // The server's read of the ask the block `blockId` shows (`servedAskOfBlock`), made once per
  // block for each read of the asks and the live text it is made from: a card keeps its served ask
  // across every draw of the document that reads neither again - a redraw of another block's view,
  // a reference's title - so those draw no card again (`AskBlockCard`). A new read of the asks
  // makes every block's served ask anew.
  const servedAsk = useMemo(() => {
    const asks = asksQuery.data ?? [];
    const byBlock = new Map<string, ServedAsk | undefined>();
    return (blockId: string): ServedAsk | undefined => {
      if (!byBlock.has(blockId)) {
        byBlock.set(blockId, servedAskOfBlock(asks, liveTextQuery.data, artifact.id, blockId));
      }
      return byBlock.get(blockId);
    };
  }, [artifact.id, asksQuery.data, liveTextQuery.data]);
  const [isNameDialogOpen, setIsNameDialogOpen] = useState(false);
  // Whether the document is drawn: set as it is drawn and cleared as it goes, so a name whose
  // read is in only after the reader left (`nameOnceRead`) reads it.
  const drawn = useRef(false);
  useEffect(() => {
    drawn.current = true;
    return () => {
      drawn.current = false;
    };
  }, []);
  /**
   * Inside `NoTooltips`, what a named version does once its write lands, in place of closing the
   * dialog at once: it reads the document's record again, whose versions then list the one just
   * made, and closes the dialog once that read is in, so the dialog's close gives the focus back to
   * its opener once and never sooner. `onSuccess` returns this, so the write stays pending until
   * then: Save and the text box stay busy, and a press in between sends nothing. The version just
   * made opens as the dialog closes. A read that is in once the document is no longer drawn
   * closes nothing and opens nothing: the reader has left the document, and the version's address
   * would take them back to it.
   */
  const nameOnceRead = async (created: Version | null): Promise<void> => {
    await queryClient.invalidateQueries({ exact: true, queryKey: ["artifact", artifact.id] });
    if (!drawn.current) return;
    setIsNameDialogOpen(false);
    if (created !== null) onVersionChange(created.number);
  };
  // Naming a version is the name dialog's form, which shows a refusal itself; a rebuild shows
  // its own beside its button.
  const nameVersion = useKeyedWrite({
    // `write` comes first: `onSuccess` reads its answer.
    write: (summary: string, bounds) => api.createArtifactVersion(artifact.id, { summary }, bounds),
    method: "POST",
    inline: true,
    label: () => `New version of ${artifact.name}`,
    onSuccess: (created) => {
      if (!tooltips) return nameOnceRead(created);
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
    () => versionsNewestFirst(artifactQuery.data ?? artifact.versions),
    [artifactQuery.data, artifact.versions]
  );
  // An issue's live spec on its own page marks the blocks its decisions and the person's last
  // read call out, and records what it shows as read.
  const specMarks = useSpecMarks({
    artifact,
    enabled: version === undefined && artifact.primary && owner.kind === "issue",
    freshness,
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
  const blockAnswered = useCallback<AskAnswered>(
    (askId) => {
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
  // click to a block - runs `focus` now, and again in the frame after each move of the drawing
  // around its target, until the reader moves on or the limit passes (`refocusWhenSettled`): the
  // page's mermaid diagrams, and this editor's own blocks, whose hosted cards and pictures draw
  // after it opened and push a target below them down. The editor's drawn root is what grows, so
  // it is what is watched. One watch runs at a time: a newer focus drops an older one's, and so
  // does the editor unbinding. `focus` answers whether it found its target, and is told whether
  // to open the folds that hide it: every run does until one has found it, since the reader asked
  // to go there and has not seen it yet, and no run after that does, so a fold the reader closes
  // over the target again stays closed, in a document where that click moves neither the focus
  // nor the selection and so ends no watch.
  const focusInEditor = useCallback(
    (focus: (reveal: boolean) => boolean | undefined) => {
      cancelEditorFocus();
      let found = focus(true) === true;
      disposeRefocusRef.current = refocusWhenSettled(() => {
        if (focus(!found)) found = true;
      }, editorRef.current?.view.dom);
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
      focusInEditor((reveal) => {
        // The hash names this block at the first run; a re-run lands only while it still does.
        if (window.location.hash !== linkHash) {
          return false;
        }
        // An id written short names the one block of this document it starts; a whole id is
        // the block's own, with nothing to resolve and no read to make.
        const whole = isIdPrefix(linkedBlockId)
          ? wholeBlockId(handle.view.dom, linkedBlockId)
          : linkedBlockId;
        if (whole === undefined) {
          return false;
        }
        if (whole !== linkedBlockId) {
          // The address carries the whole id from here on, so one copied off the page names
          // the block outright; replacing it leaves no history entry behind, as the rewrite
          // of an item address does.
          linkHash = blockFragment(whole);
          followedHashRef.current = linkHash;
          window.history.replaceState(null, "", linkHash);
        }
        const landed = handle.focusBlock(whole, { reveal });
        onBlockLandedRef.current?.(handle, whole);
        return landed;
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
  }, [followBlockHash, routedHash]);
  // Google Docs' chord for the selection bar's Comment button, on the button's own path. It is
  // offered while this editor has focus, holds a selection and takes edits; anywhere else - a
  // comment composer, an ask card's field, a read-only or historical document, which cannot hold
  // focus - the chord does nothing. `inEditable` because the editor is where it is pressed. A
  // document is its own scope, since the issue page and a project's document page both render
  // one.
  useKeymapScope("document");
  useKeymap("document", [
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
  ]);

  useEffect(() => {
    onToolbarChange?.({
      artifactId: artifact.id,
      connection,
      pending,
      copyBlockLink,
      isNamingVersion: nameVersion.isPending,
      requestNamedVersion,
      versions,
    });
  }, [
    artifact.id,
    connection,
    pending,
    copyBlockLink,
    nameVersion.isPending,
    onToolbarChange,
    requestNamedVersion,
    versions,
  ]);

  // Separate from the reporting effect above (whose cleanup would otherwise fire — and
  // transiently clear the parent's toolbar — on every dependency change, not just on unmount).
  // This one's only job is telling the parent there is no longer a toolbar to show once this
  // artifact's instance is gone, so switching documents can't leave the header holding a stale
  // `requestNamedVersion` that would name a version on the artifact the user navigated away from.
  useEffect(() => {
    return () => onToolbarChange?.(undefined);
  }, [onToolbarChange]);

  // The address names this document by owner and slug, which a removal frees: the address's
  // not-found branch finds the edits this browser kept of it through this record
  // (`KeptEditsNotFound`). An issue's address takes the slug or the file name.
  useEffect(() => {
    if (owner.kind === "issue") {
      for (const slug of [artifact.slug, artifact.name]) {
        recordShownDocument({ issue: owner.key }, slug, artifact.id);
      }
    } else {
      recordShownDocument({ project: owner.project }, owner.slug, artifact.id);
    }
  }, [artifact.id, artifact.name, artifact.slug, owner]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: `isClosed` is what this reset is of: a close or a reopen drops the refusal the closed document's last Comment gave, and the reset reads nothing of it.
  useEffect(() => {
    setQuoteRefusal(undefined);
  }, [isClosed]);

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
      {removedAdmission === undefined ? null : (
        // The document is gone or deleted: no room takes what this browser kept of it, and the
        // page keeps every such row and shows it here, where the editor was.
        <div className="space-y-3" data-testid="removed-document">
          <p className={failedText} role="alert">
            {removedAdmission.message}
          </p>
          <KeptEditsPanel
            answer={{ kind: removedAdmission.kind }}
            artifactId={artifact.id}
            login={user.login}
          />
        </div>
      )}
      <DocumentRepairPanel
        artifactName={artifact.name}
        isClosed={isClosed}
        message={repairError?.message}
        owner={owner}
      />
      {rebuildError === undefined ? null : (
        <DocumentRebuildPanel
          artifactName={artifact.name}
          error={rebuild.error}
          isError={rebuild.isError}
          isPending={rebuild.isPending}
          message={rebuildError.message}
          onRebuild={() => rebuild.mutate()}
        />
      )}
      {/* The server admits a socket read-only for a closed issue as it does for a page the
          fleet's schema numbers do not admit, so the admission alone cannot say whether a reload
          would help. The close state the page holds now decides: while the issue is open, a
          reload opens a new socket the server admits on the issue as it stands, so a reload makes
          the document editable again. A closed issue shows its own line above instead, and a
          socket that is not connected shows nothing: its reconnect's admission decides. */}
      {schemaReadOnly && !isClosed && connection === "connected" ? <p>Reload to edit.</p> : null}
      {/* Keep the navigator's place while a past version hides it. */}
      <OpenDecisionsBar
        decisions={openBlockAsks}
        hidden={version !== undefined}
        onFocusBlock={(blockId) =>
          focusInEditor((reveal) => editorRef.current?.focusBlock(blockId, { reveal }))
        }
        source={textSource}
      />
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
      {/* The editor paints the body and draws references as decorations; see the reading list's
          `document-body` surface. */}
      {hasShownCurrent ? (
        <LiveDocumentBody
          artifactId={artifact.id}
          artifactName={artifact.name}
          artifactSlug={artifact.slug}
          blockAsks={blockAsks}
          blockMarks={specMarks.marks}
          cancelEditorFocus={cancelEditorFocus}
          definePlace={documentPlace(artifact)}
          documentRef={documentRef}
          focusInEditor={focusInEditor}
          freshness={freshness}
          highlightTerm={highlightTerm}
          hostedBlockId={hostedBlockId}
          insertMenus={insertMenus}
          isClosed={isClosed}
          login={user.login}
          onAskAnswered={blockAnswered}
          onEditorConstructed={onEditorConstructed}
          onEditorHandle={onBodyEditorHandle}
          onFollowBlockHash={followBlockHashOnBind}
          onLiveState={setLiveState}
          onQuoteRefused={setQuoteRefusal}
          owner={owner}
          pastVersion={version !== undefined}
          requirementCoverage={requirementCoverage}
          servedAsk={servedAsk}
          textSource={textSource}
          undo={undo}
        />
      ) : null}
      {version === undefined ? null : (
        <DocumentVersionPanel
          artifact={artifact}
          asks={blockAsks}
          highlight={highlight}
          isError={versionQuery.isError}
          isPending={versionQuery.isPending}
          liveMarkdown={liveMarkdown}
          owner={owner}
          servedAsk={servedAsk}
          showDiff={showDiff}
          typedBlockNames={typedBlockNames}
          version={version}
          versionMarkdown={versionMarkdown}
          versions={versions}
        />
      )}
    </section>
  );
}
