import type { Ask } from "@legion/contracts";
import { decodeBlockId } from "@legion/contracts/dispatch-block-ref";
import type { DocumentJSON, YDoc } from "@legion/proof-editor";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useContext, useEffect, useMemo, useRef, useState } from "react";
import { isText } from "../../api/artifact-version";
import { api, isReadRefusal } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { Timestamp } from "../../components/list/age";
import { useKeymap } from "../../hooks/keymap";
import type { DefinitionPlace } from "../inbox/ask-rewrite";
import { DefinePopover } from "../inbox/DefinePopover";
import { useLinkOpener } from "../refs/link-open";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ReadTogether, usePageReadsPending } from "../refs/reference-reads-together";
import { watchPicturePath } from "../refs/reference-target";
import type { DocumentOwner } from "../refs/routes";
import { documentSourceOf } from "../refs/text-references";
import { theReaderCameBack } from "../shell/PlaceAfterBack";
import { AskBlockCard } from "./AskBlockCard";
import { type ChangeBaseline, changeMarksAgainst } from "./change-marks";
import { CHANGED_TEXT_SENTENCE } from "./changed-text";
import { colorForLogin } from "./connection";
import { defineKey, useDocumentDefine } from "./document-define";
import { classifyIssueQueryParagraph, DocumentParagraphs } from "./document-paragraphs";
import { type DocumentQuoteReply, documentQuoteKey } from "./document-quote";
import { DocumentReferences } from "./document-references";
import { createDoc, type EditorHandle } from "./editor";
import { EditorTableControls, useEditorTableFrames } from "./editor-table-frames";
import { useFollowedHash } from "./followed-hash";
import type { Highlight } from "./highlight";
import { embedHighlight } from "./highlight";
import { refocusWhenSettled } from "./refocus-when-settled";
import { DocumentRuntime } from "./runtime";
import { compiledBlockSchema } from "./schema";
import {
  type AskBlockHost,
  recordedAnswer,
  recordsWholeAnswer,
  type ServedAsk,
} from "./typed-block-drawing";

export interface VersionViewProps {
  artifactId: string;
  asks: readonly Ask[];
  changeBaseline?: ChangeBaseline;
  createdAt: string | undefined;
  definePlace: DefinitionPlace | undefined;
  factsInHeader?: boolean;
  highlight: Highlight | undefined;
  issueKey: string | null;
  keepsDrawnOnRefusal?: boolean;
  keyScope: "document" | "inbox";
  onQuoteReply?: DocumentQuoteReply;
  owner: DocumentOwner | undefined;
  servedAsk?: (blockId: string) => ServedAsk | undefined;
  version: number;
}

export function VersionView({
  artifactId,
  asks,
  changeBaseline,
  createdAt,
  definePlace,
  factsInHeader = false,
  highlight,
  issueKey,
  keepsDrawnOnRefusal = false,
  keyScope,
  onQuoteReply,
  owner,
  servedAsk,
  version,
}: VersionViewProps): ReactNode {
  const root = useRef<HTMLDivElement>(null);
  const [askBlockHosts, setAskBlockHosts] = useState<readonly AskBlockHost[]>([]);
  const recordedAsks = useMemo(() => {
    const recorded = new Map<number, ServedAsk>();
    for (const { key, node } of askBlockHosts) {
      if (typeof node.attrs.state === "string") {
        recorded.set(key, { rendered: recordedAnswer(node.attrs) });
      }
    }
    return recorded;
  }, [askBlockHosts]);
  const [editorHandle, setEditorHandle] = useState<EditorHandle | undefined>(undefined);
  const [highlightMissing, setHighlightMissing] = useState(false);
  const [renderError, setRenderError] = useState<string | undefined>(undefined);
  const { createEditor } = useContext(DocumentRuntime);
  const versionQuery = useQuery({
    queryKey: ["artifact", artifactId, "version", version],
    queryFn: () => api.getArtifactVersion(artifactId, version),
  });
  const definable = definePlace !== undefined;
  const { define, definition } = useDocumentDefine(
    root,
    definePlace === undefined ? undefined : { ...definePlace, version },
    asks,
    "d"
  );
  useKeymap(keyScope, [
    ...(definable ? [defineKey(root, () => editorHandle)] : []),
    ...(onQuoteReply === undefined ? [] : [documentQuoteKey(() => editorHandle, onQuoteReply)]),
  ]);
  const login = useQuery(whoAmIQuery()).data?.login;
  const queryClient = useQueryClient();
  const tree = (isText(versionQuery.data) ? versionQuery.data.markdown_tree : undefined) as
    | DocumentJSON
    | undefined;
  const { openTableFrames, tables } = useEditorTableFrames(artifactId, version, tree !== undefined);
  const markdown = isText(versionQuery.data) ? versionQuery.data.markdown : undefined;
  const textSource = useMemo(() => documentSourceOf(artifactId, issueKey), [artifactId, issueKey]);
  const openLink = useLinkOpener();

  const highlightBy = highlight?.by;
  const highlightId = highlight?.id;
  const highlightQuote = highlight?.quote;
  const highlighted = useMemo(
    () =>
      highlightBy === undefined || highlightId === undefined || highlightQuote === undefined
        ? undefined
        : { by: highlightBy, id: highlightId, quote: highlightQuote },
    [highlightBy, highlightId, highlightQuote]
  );
  const baselineMarkdown = changeBaseline?.markdown;
  const baselineTree = changeBaseline?.tree;
  const baseline = useMemo(
    () =>
      baselineMarkdown === undefined
        ? undefined
        : { markdown: baselineMarkdown, tree: baselineTree },
    [baselineMarkdown, baselineTree]
  );
  useEffect(() => {
    const parent = root.current;
    if (parent === null || markdown === undefined || login === undefined) {
      return;
    }

    let ydoc: YDoc | undefined;
    let handle: EditorHandle | undefined;
    let mounted = true;
    let disposeRefocus = () => {};
    setRenderError(undefined);
    const mount = async () => {
      const doc = await createDoc();
      if (!mounted) {
        doc.destroy();
        return;
      }
      ydoc = doc;
      const editor = await createEditor(parent, {
        access: "read",
        awareness: null,
        blockSchema: compiledBlockSchema,
        heatMapMode: "hidden",
        onAskBlockHosts: setAskBlockHosts,
        openLink,
        onDefine: definable ? define : undefined,
        onQuoteReply,
        tableFrames: openTableFrames(),
        user: { color: colorForLogin(login), name: login },
        watchPicture: (route, onPicture) => watchPicturePath(queryClient, route, onPicture),
        ydoc: doc,
      });
      handle = editor;
      if (!mounted) {
        editor.destroy();
        return;
      }
      if (tree === undefined) {
        editor.setMarkdown(markdown);
      }
      const embedded =
        highlighted === undefined
          ? undefined
          : embedHighlight(tree ?? (editor.view.state.doc.toJSON() as DocumentJSON), highlighted);
      if (embedded !== undefined) {
        editor.setDocumentJSON(embedded);
      } else if (tree !== undefined) {
        editor.setDocumentJSON(tree);
      }
      if (baseline !== undefined) {
        await warmMarkdownRenderer().catch(() => undefined);
        if (!mounted) return;
        editor.setChangeDecorations(changeMarksAgainst(baseline, editor.view.state.doc));
      }
      editor.reveal();
      setHighlightMissing(highlighted !== undefined && embedded === undefined);
      setEditorHandle(editor);
      if (embedded !== undefined && highlighted !== undefined) {
        let found = editor.focusMark(highlighted.id);
        disposeRefocus = refocusWhenSettled(() => {
          if (editor.focusMark(highlighted.id, { reveal: !found })) found = true;
        }, editor.view.dom);
      }
    };
    mount().catch((error: unknown) => {
      handle?.destroy();
      handle = undefined;
      setEditorHandle(undefined);
      if (mounted) {
        setRenderError(error instanceof Error ? error.message : String(error));
      }
    });

    return () => {
      mounted = false;
      disposeRefocus();
      handle?.destroy();
      ydoc?.destroy();
      setEditorHandle(undefined);
    };
  }, [
    baseline,
    createEditor,
    define,
    definable,
    highlighted,
    login,
    markdown,
    onQuoteReply,
    openLink,
    openTableFrames,
    queryClient,
    tree,
  ]);

  const followed = useFollowedHash();
  useEffect(() => {
    const blockId =
      keyScope === "document" && followed.hash.startsWith("#b-")
        ? decodeBlockId(followed.hash.slice(3))
        : undefined;
    if (editorHandle === undefined || blockId === undefined || theReaderCameBack()) return;
    let found = editorHandle.focusBlock(blockId);
    return refocusWhenSettled(() => {
      if (editorHandle.focusBlock(blockId, { reveal: !found })) found = true;
    }, editorHandle.view.dom);
  }, [editorHandle, followed, keyScope]);

  usePageReadsPending(versionQuery.isPending);

  if (versionQuery.isPending) {
    return <p aria-busy="true">Loading version…</p>;
  }
  if (
    markdown === undefined ||
    (!keepsDrawnOnRefusal && versionQuery.isError && isReadRefusal(versionQuery.error))
  ) {
    return <p>Could not load this document version.</p>;
  }

  return (
    <section
      aria-busy={(editorHandle === undefined && renderError === undefined) || undefined}
      aria-label={`Document version ${version}`}
      className="space-y-3"
    >
      {factsInHeader ? null : (
        <h2>
          Version {version}
          {createdAt === undefined ? null : (
            <span>
              {" · "}
              <Timestamp at={createdAt} />
            </span>
          )}
        </h2>
      )}
      {highlightMissing ? <p role="status">{CHANGED_TEXT_SENTENCE}</p> : null}
      {renderError === undefined ? null : (
        <p role="alert">This version could not be rendered: {renderError}</p>
      )}
      {definition === undefined ? null : <DefinePopover {...definition} />}
      <article aria-label="Document" className="dispatch-doc" data-read-only="true">
        <div ref={root} />
        {}
        <ReadTogether waiting={renderError === undefined}>
          <EditorTableControls tables={tables} />
          <DocumentReferences editor={editorHandle} source={textSource} />
          <DocumentParagraphs
            classifier={classifyIssueQueryParagraph}
            editor={editorHandle}
            highlight={highlighted}
            replacesSource={baseline === undefined}
          />
          {askBlockHosts.map((host) => {
            const blockId = String(host.node.attrs.blockId);
            return (
              <AskBlockCard
                ask={asks.find((candidate) => candidate.block_id === blockId)}
                host={host}
                inBody={false}
                key={host.key}
                owner={owner}
                readOnly
                rowResolution={false}
                served={
                  (recordsWholeAnswer(host.node.attrs) ? undefined : servedAsk?.(blockId)) ??
                  recordedAsks.get(host.key)
                }
              />
            );
          })}
        </ReadTogether>
      </article>
    </section>
  );
}
