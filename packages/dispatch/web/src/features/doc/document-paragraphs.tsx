import type { EditorLineHosts } from "@legion/proof-editor";
import {
  Activity,
  createContext,
  lazy,
  type ReactNode,
  Suspense,
  useContext,
  useLayoutEffect,
  useState,
} from "react";
import { createPortal } from "react-dom";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { PopupContainer } from "../../components/panel-nesting";
import { parseIssueListReference } from "../refs/routes";
import {
  type ClassifyStandaloneParagraph,
  classifyParagraphHosts,
  NO_PARAGRAPH_HOSTS,
  ParagraphReadTiming,
  portalKey,
  StandaloneParagraphClassifier,
  type TimedParagraphHost,
} from "../refs/standalone-paragraphs";
import { importWhenOnline } from "../shell/DeploymentResilience";
import type { EditorHandle } from "./editor";
import type { Highlight } from "./highlight";

const IssueQueryTable = lazy(() =>
  importWhenOnline(() => import("../project/IssueQueryTable")).then(({ IssueQueryTable }) => ({
    default: IssueQueryTable,
  }))
);

export const DocumentParagraphsActive = createContext(true);

export const classifyIssueQueryParagraph: ClassifyStandaloneParagraph = (source) => {
  const query = parseIssueListReference(source);
  if (query === undefined) return undefined;
  return {
    kind: "issue-query",
    placement: "replace",
    waitForEdits: true,
    children: (ordinal, readAfter = 0) => (
      <Suspense fallback={<LoadingSkeleton label="Loading issues" />}>
        <IssueQueryTable query={query} readAfter={readAfter} stateKey={`list${ordinal}`} />
      </Suspense>
    ),
  };
};

export const classifyDocumentParagraph: ClassifyStandaloneParagraph = classifyIssueQueryParagraph;

export function DocumentParagraphs({
  classifier,
  editor,
  highlight,
  replacesSource = false,
}: {
  readonly classifier?: ClassifyStandaloneParagraph;
  readonly editor: EditorHandle | undefined;
  readonly highlight?: Highlight;
  readonly replacesSource?: boolean;
}): ReactNode {
  const active = useContext(DocumentParagraphsActive);
  const contextClassifier = useContext(StandaloneParagraphClassifier);
  const classify = classifier ?? contextClassifier;
  const [paragraphReads] = useState(() => new ParagraphReadTiming());
  const [drawn, setDrawn] = useState<{
    editor: EditorHandle;
    hosts: readonly TimedParagraphHost[];
  }>();
  const hosts = drawn !== undefined && drawn.editor === editor ? drawn.hosts : NO_PARAGRAPH_HOSTS;
  const [popupContainer] = useState(() => {
    const container = document.createElement("div");
    container.style.display = "contents";
    return container;
  });
  const showsWidgets = active && hosts.length > 0 && classify !== undefined;
  useLayoutEffect(() => {
    if (!showsWidgets) return;
    // Body-portaled controls must leave the page with their tab.
    document.body.append(popupContainer);
    return () => popupContainer.remove();
  }, [showsWidgets, popupContainer]);
  useLayoutEffect(() => {
    if (editor === undefined || classify === undefined) return;
    const replaces: EditorLineHosts["replaces"] = (source, paragraph) => {
      if (classify(source)?.placement !== "replace") return false;
      if (highlight === undefined) return true;
      const mark = paragraph.type.schema.marks.proofComment?.create({
        by: highlight.by,
        id: highlight.id,
      });
      return mark === undefined || !paragraph.rangeHasMark(0, paragraph.content.size, mark);
    };
    let registered = true;
    editor.setLineHosts({
      accepts: (source) => classify(source) !== undefined,
      ...(replacesSource ? { replaces } : {}),
      changed: (lines) => {
        if (!registered) return;
        const hosts = classifyParagraphHosts(lines, classify);
        setDrawn({
          editor,
          hosts: paragraphReads.draw(editor, hosts, ({ blockId, element }) => blockId ?? element),
        });
      },
    });
    return () => {
      registered = false;
      editor.setLineHosts(null);
    };
  }, [classify, editor, highlight, paragraphReads, replacesSource]);
  if (classify === undefined || editor === undefined) return null;
  // Keep widget DOM for the tab's scroll restoration while React pauses hidden effects.
  return hosts.map(({ element, ordinal, paragraph, readAfter }) =>
    createPortal(
      <PopupContainer.Provider value={popupContainer}>
        <Activity mode={active ? "visible" : "hidden"}>
          {paragraph.children(ordinal, readAfter)}
        </Activity>
      </PopupContainer.Provider>,
      element,
      `paragraph-${portalKey(element)}`
    )
  );
}
