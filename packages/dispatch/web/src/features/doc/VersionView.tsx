import { decodeBlockId } from "@legion/contracts/dispatch-block-ref";
import type { DocumentJSON, YDoc } from "@legion/proof-editor";
import { versionBlockIds } from "@legion/proof-editor/display";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useContext, useEffect, useMemo, useRef, useState } from "react";
import { useLocation } from "react-router-dom";

import { isText } from "../../api/artifact-version";
import { api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { Ask } from "../../api/types";
import type { DefinitionPlace } from "../inbox/ask-rewrite";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ReadTogether, usePageReadsPending } from "../refs/reference-reads-together";
import { watchPicturePath } from "../refs/reference-target";
import type { DocumentOwner } from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";
import { textSourceOf } from "../refs/text-references";
import { useKeymap } from "../shell/keymap";
import { AskBlockCard } from "./AskBlockCard";
import { type ChangeBaseline, changeMarksAgainst } from "./change-marks";
import { CHANGED_TEXT_SENTENCE } from "./changed-text";
import { colorForLogin } from "./connection";
import { defineKey, useDocumentDefine } from "./document-define";
import { type DocumentQuoteReply, documentQuoteKey } from "./document-quote";
import { DocumentReferences, useReferenceClick } from "./document-references";
import { createDoc, type EditorHandle } from "./editor";
import type { Highlight } from "./highlight";
import { embedHighlight } from "./highlight";
import { refocusWhenSettled } from "./refocus-when-settled";
import { DocumentRuntime } from "./runtime";
import { compiledBlockSchema } from "./schema";
import { type AskBlockHost, recordsAnswerState, type ServedAsk } from "./typed-block-drawing";

export interface VersionViewProps {
  artifactId: string;
  asks: readonly Ask[];
  changeBaseline?: ChangeBaseline;
  createdAt: string | undefined;
  definePlace: DefinitionPlace | undefined;
  highlight: Highlight | undefined;
  issueKey: string | null;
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
  highlight,
  issueKey,
  keyScope,
  onQuoteReply,
  owner,
  servedAsk,
  version,
}: VersionViewProps): ReactNode {
  const root = useRef<HTMLDivElement>(null);
  const [askBlockHosts, setAskBlockHosts] = useState<readonly AskBlockHost[]>([]);
  const [editorHandle, setEditorHandle] = useState<EditorHandle | undefined>(undefined);
  const [highlightMissing, setHighlightMissing] = useState(false);
  const [renderError, setRenderError] = useState<string | undefined>(undefined);
  const { createEditor } = useContext(DocumentRuntime);
  const versionQuery = useQuery({
    queryKey: ["artifact", artifactId, "version", version],
    queryFn: () => api.getArtifactVersion(artifactId, version),
  });
  const definable = definePlace !== undefined;
  const { define, popover: definition } = useDocumentDefine(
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
  const markdown = isText(versionQuery.data) ? versionQuery.data.markdown : undefined;
  const textSource = useMemo(
    () => textSourceOf("artifact", artifactId, issueKey),
    [artifactId, issueKey]
  );
  const followReference = useReferenceClick();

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
        onDefine: definable ? define : undefined,
        onQuoteReply,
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
      const versionTree =
        tree === undefined ? undefined : versionBlockIds(tree, editor.view.state.schema);
      const embedded =
        highlighted === undefined
          ? undefined
          : embedHighlight(
              versionTree ?? (editor.view.state.doc.toJSON() as DocumentJSON),
              highlighted
            );
      if (embedded !== undefined) {
        editor.setDocumentJSON(embedded);
      } else if (versionTree !== undefined) {
        editor.setDocumentJSON(versionTree);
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
      if (baseline === undefined) return;
      await warmMarkdownRenderer().catch(() => undefined);
      if (!mounted) return;
      editor.setChangeDecorations(changeMarksAgainst(baseline, editor.view.state.doc));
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
    queryClient,
    tree,
  ]);

  const { hash } = useLocation();
  const blockId =
    keyScope === "document" && hash.startsWith("#b-") ? decodeBlockId(hash.slice(3)) : undefined;
  useEffect(() => {
    if (editorHandle === undefined || blockId === undefined) return;
    let found = editorHandle.focusBlock(blockId);
    return refocusWhenSettled(() => {
      if (editorHandle.focusBlock(blockId, { reveal: !found })) found = true;
    }, editorHandle.view.dom);
  }, [blockId, editorHandle]);

  usePageReadsPending(versionQuery.isPending);

  if (versionQuery.isPending) {
    return <p>Loading version…</p>;
  }
  if (versionQuery.isError || markdown === undefined) {
    return <p>Could not load this document version.</p>;
  }

  return (
    <section aria-label={`Document version ${version}`} className="space-y-3">
      <h2>
        Version {version}
        {createdAt === undefined ? null : (
          <span>
            {" · "}
            <Timestamp at={createdAt} />
          </span>
        )}
      </h2>
      {highlightMissing ? <p role="status">{CHANGED_TEXT_SENTENCE}</p> : null}
      {renderError === undefined ? null : (
        <p role="alert">This version could not be rendered: {renderError}</p>
      )}
      {definition}
      {/* biome-ignore lint/a11y/useKeyWithClickEvents: dispatch:// link clicks bubble here; the
      editor already handles keyboard activation of its own links. */}
      <article
        aria-label="Document"
        className="dispatch-doc"
        data-read-only="true"
        onClick={followReference}
      >
        <div ref={root} />
        {}
        <ReadTogether waiting={renderError === undefined}>
          <DocumentReferences editor={editorHandle} source={textSource} />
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
                served={recordsAnswerState(host.node.attrs) ? undefined : servedAsk?.(blockId)}
              />
            );
          })}
        </ReadTogether>
      </article>
    </section>
  );
}
