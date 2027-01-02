import type { DispatchReadingSurface, DisplayTree } from "@legion/contracts";
import { Count } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type ReactNode,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { createPortal } from "react-dom";
import { primarySpec } from "../../api/issue-cache";
import { heldIssueQuery, issueQueryToFetch } from "../../api/queries";
import { floatLayer } from "../../components/float-layer";
import { LabelsInline } from "../../components/list/labels";
import { PriorityBadge } from "../../components/list/priority";
import { StatusPill } from "../../components/list/status";
import { PANEL_ATTRIBUTE } from "../../components/panel-attribute";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { statusText } from "../../lib/issue-status";
import * as previewCard from "../../lib/ref-preview-card";
import { REF_PREVIEW_CARD_ID, refPreviewCardContains } from "../../lib/ref-preview-card";
import { valueStore } from "../../lib/value-store";
import { textPrimaryOnSurface } from "../../theme/classes";
import {
  card,
  linkText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { issuePriority } from "../issue/issue-priority";
import { AgentName } from "./AgentName";
import { type BlockItemKind, itemOfBlock } from "./block-reference";
import { focusedCopyOf } from "./focus-copies";
import { MarkdownPreview } from "./MarkdownPreview";
import { renderWithEngine } from "./markdown-engine";
import { PostPreview } from "./PostBody";
import { EditedMark } from "./PostMarks";
import { type PostDeletion, postDeletion } from "./post-marks";
import { REF_PREVIEW_CLOSE_DELAY_MS, REF_PREVIEW_OPEN_DELAY_MS } from "./ref-preview-timing";
import { ReferenceHostIs } from "./reference-host";
import {
  artifactTextQuery,
  REFERENCE_READ,
  useBlockDocument,
  useReferenceQuery,
} from "./reference-queries";
import {
  blockText,
  blockTextTree,
  prefetchReference,
  useReferenceData,
  useReferenceHref,
} from "./reference-target";
import {
  type DispatchReferenceRoute,
  isProjectRoute,
  parseNodeReference,
  shortForm,
} from "./routes";
import { referenceTargetKind } from "./target-id";
import { targetTextIsWhole } from "./target-text-extent";
import { EMPTY_CUT, type TaskCommentScope, WHOLE_TEXT } from "./task-comments";
import { documentSourceOf, type TextSource, textSourceOf } from "./text-references";
import { textHead, treeHead } from "./tree-fragment";
import { WorkspaceLink } from "./WorkspaceLink";

const TRIGGER_SELECTOR = "[data-dispatch-ref],[data-dispatch-href]";

interface PreviewTarget {
  readonly anchor: HTMLElement;
  readonly route: DispatchReferenceRoute;
}

interface PreviewState {
  readonly phase: "pending" | "open";
  readonly target: PreviewTarget;
}

const preview = valueStore<PreviewState | undefined>(undefined);
const dismissed = new WeakSet<Element>();
let openTimer = 0;
let closeTimer = 0;

function setState(next: PreviewState | undefined): void {
  if (next?.target !== preview.get()?.target) {
    window.clearTimeout(openTimer);
    window.clearTimeout(closeTimer);
  }
  if (next?.phase === "open") dismissed.delete(next.target.anchor);
  preview.set(next);
}

const refPreview = {
  hoverStart(anchor: HTMLElement, route: DispatchReferenceRoute): void {
    const target: PreviewTarget = { anchor, route };
    setState({ phase: "pending", target });
    openTimer = window.setTimeout(
      () => setState({ phase: "open", target }),
      REF_PREVIEW_OPEN_DELAY_MS
    );
  },
  leave(): void {
    const state = preview.get();
    if (state === undefined) {
      return;
    }
    if (state.phase === "pending") {
      setState(undefined);
      return;
    }
    window.clearTimeout(closeTimer);
    closeTimer = window.setTimeout(() => setState(undefined), REF_PREVIEW_CLOSE_DELAY_MS);
  },
  reenter(): void {
    window.clearTimeout(closeTimer);
  },
  focus(anchor: HTMLElement, route: DispatchReferenceRoute): void {
    setState({ phase: "open", target: { anchor, route } });
  },
  blur(anchor: HTMLElement): void {
    if (preview.get()?.target.anchor === anchor) {
      setState(undefined);
    }
  },
  reposition(): void {
    const state = preview.get();
    if (state !== undefined) {
      setState({ ...state });
    }
  },
};

export function closeRefPreview(): void {
  setState(undefined);
}

function triggerOf(node: EventTarget | null): HTMLElement | null {
  return node instanceof Element ? node.closest<HTMLElement>(TRIGGER_SELECTOR) : null;
}

function anchorWhileOpen(state: PreviewState | undefined): HTMLElement | undefined {
  return state?.phase === "open" ? state.target.anchor : undefined;
}

function inHoverZone(node: EventTarget | null): boolean {
  const state = preview.get();
  return (
    state !== undefined && (triggerOf(node) === state.target.anchor || refPreviewCardContains(node))
  );
}

function routeOf(trigger: HTMLElement): DispatchReferenceRoute | undefined {
  const reference =
    trigger.getAttribute("data-dispatch-ref") ?? trigger.getAttribute("data-dispatch-href");
  return reference === null ? undefined : parseNodeReference(reference);
}

const READER_INPUT_GRACE_MS = 100;

let lastInputAt = Number.NEGATIVE_INFINITY;

function placeOf(element: HTMLElement): { left: number; top: number } {
  const box = element.getBoundingClientRect();
  return { left: Math.round(box.left), top: Math.round(box.top) };
}

function attachTriggers(): () => void {
  let anchorWas: { anchor: HTMLElement; left: number; top: number } | undefined;
  let keptUnderAStillPointer = false;
  let pointerWas: { x: number; y: number } | undefined;
  let broughtUnderAStillPointer: HTMLElement | undefined;
  const hover = (trigger: HTMLElement) => {
    if (previewCard.hoverPreviewsOff(trigger)) {
      return;
    }
    const route = routeOf(trigger);
    if (route !== undefined) {
      keptUnderAStillPointer = false;
      anchorWas = { anchor: trigger, ...placeOf(trigger) };
      refPreview.hoverStart(trigger, route);
    }
  };
  const onReaderInput = (event: Event) => {
    lastInputAt = event.timeStamp;
  };
  const onPointerMove = (event: PointerEvent) => {
    const moved =
      pointerWas === undefined || event.clientX !== pointerWas.x || event.clientY !== pointerWas.y;
    pointerWas = { x: event.clientX, y: event.clientY };
    if (!moved) {
      return;
    }
    lastInputAt = event.timeStamp;
    const brought = broughtUnderAStillPointer;
    broughtUnderAStillPointer = undefined;
    if (
      brought !== undefined &&
      brought === triggerOf(event.target) &&
      event.pointerType !== "touch" &&
      event.buttons === 0 &&
      !inHoverZone(event.target)
    ) {
      hover(brought);
      return;
    }
    if (!keptUnderAStillPointer) {
      return;
    }
    keptUnderAStillPointer = false;
    if (!inHoverZone(event.target)) {
      refPreview.leave();
    }
  };
  const onPointerOver = (event: PointerEvent) => {
    const trigger = triggerOf(event.target);
    if (trigger === null || trigger !== triggerOf(event.relatedTarget)) {
      broughtUnderAStillPointer = undefined;
    }
    if (inHoverZone(event.target)) {
      if (!inHoverZone(event.relatedTarget)) {
        keptUnderAStillPointer = false;
        refPreview.reenter();
      }
      return;
    }
    if (event.pointerType === "touch" || event.buttons !== 0) {
      return;
    }
    if (trigger === null || trigger === triggerOf(event.relatedTarget)) {
      return;
    }
    if (event.clientX === pointerWas?.x && event.clientY === pointerWas.y) {
      broughtUnderAStillPointer = trigger;
      return;
    }
    hover(trigger);
  };
  const onPointerOut = (event: PointerEvent) => {
    if (!inHoverZone(event.target) || inHoverZone(event.relatedTarget)) {
      return;
    }
    const anchor = anchorWhileOpen(preview.get());
    if (
      anchor !== undefined &&
      anchorWas?.anchor === anchor &&
      event.timeStamp - lastInputAt > READER_INPUT_GRACE_MS
    ) {
      const place = placeOf(anchor);
      if (place.left !== anchorWas.left || place.top !== anchorWas.top) {
        anchorWas = { anchor, ...place };
        keptUnderAStillPointer = true;
        refPreview.reposition();
        return;
      }
    }
    refPreview.leave();
  };
  const onFocusIn = (event: FocusEvent) => {
    const trigger = triggerOf(event.target);
    if (trigger === null || !trigger.matches(":focus-visible")) {
      return;
    }
    const copied = focusedCopyOf(trigger);
    if (copied !== undefined && dismissed.has(copied)) {
      dismissed.delete(copied);
      dismissed.add(trigger);
      return;
    }
    const route = routeOf(trigger);
    if (route !== undefined) {
      refPreview.focus(trigger, route);
    }
  };
  const onFocusOut = (event: FocusEvent) => {
    const trigger = triggerOf(event.target);
    if (trigger !== null && !refPreviewCardContains(event.relatedTarget)) {
      refPreview.blur(trigger);
    }
  };
  let caretIn: HTMLElement | undefined;
  const onSelectionChange = () => {
    const at = document.getSelection()?.anchorNode ?? null;
    const element = at instanceof Element ? at : (at?.parentElement ?? null);
    const trigger = triggerOf(element);
    if (trigger?.isContentEditable && previewCard.hoverPreviewsOff(trigger)) {
      const route = routeOf(trigger);
      if (route !== undefined && caretIn !== trigger) {
        caretIn = trigger;
        refPreview.focus(trigger, route);
      }
      return;
    }
    if (caretIn !== undefined) {
      refPreview.blur(caretIn);
      caretIn = undefined;
    }
  };
  document.addEventListener("pointermove", onPointerMove, { passive: true });
  document.addEventListener("pointerover", onPointerOver);
  document.addEventListener("pointerout", onPointerOut);
  document.addEventListener("focusin", onFocusIn);
  document.addEventListener("focusout", onFocusOut);
  document.addEventListener("selectionchange", onSelectionChange);
  document.addEventListener("wheel", onReaderInput, { capture: true, passive: true });
  document.addEventListener("keydown", onReaderInput, { capture: true, passive: true });
  document.addEventListener("pointerdown", onReaderInput, { capture: true, passive: true });
  return () => {
    document.removeEventListener("pointermove", onPointerMove);
    document.removeEventListener("pointerover", onPointerOver);
    document.removeEventListener("pointerout", onPointerOut);
    document.removeEventListener("focusin", onFocusIn);
    document.removeEventListener("focusout", onFocusOut);
    document.removeEventListener("selectionchange", onSelectionChange);
    document.removeEventListener("wheel", onReaderInput, { capture: true });
    document.removeEventListener("keydown", onReaderInput, { capture: true });
    document.removeEventListener("pointerdown", onReaderInput, { capture: true });
  };
}

function Heading({ children }: { children: ReactNode }): ReactNode {
  return <span className={`block font-semibold ${linkText}`}>{children}</span>;
}

function HeadingEdited({
  at,
  deleted,
}: {
  at: string | null | undefined;
  deleted: PostDeletion | null;
}): ReactNode {
  return <EditedMark at={at} className={`font-normal ${textMutedOnSurface}`} deleted={deleted} />;
}

function Body({
  deleted = null,
  markdown,
  source,
  taskComments,
  tree,
  wholeText = false,
}: {
  deleted?: PostDeletion | null;
  markdown: string;
  source?: TextSource;
  taskComments: TaskCommentScope;
  tree: DisplayTree | undefined;
  wholeText?: boolean;
}): ReactNode {
  return (
    <PostPreview
      taskComments={taskComments}
      className={`mt-1 ${textSecondaryOnSurface}`}
      deleted={deleted}
      lines={3}
      markdown={markdown}
      source={source}
      surface="reference-hover-card"
      tree={tree}
      wholeText={wholeText}
    />
  );
}

const SPEC_PREVIEW_CHARS = 512;
const SPEC_PREVIEW_BOUND = { maxNodes: 384, wholeWords: true };

function IssuePreview({ route }: { route: DispatchReferenceRoute }): ReactNode {
  const key = "key" in route ? route.key : undefined;
  const queryClient = useQueryClient();
  const read = useMemo(() => issueQueryToFetch(queryClient, key), [queryClient, key]);
  const { data: received } = useQuery({
    ...read,
    ...REFERENCE_READ,
    enabled: key !== undefined,
  });
  const { data: held } = useQuery({
    ...heldIssueQuery(queryClient, key),
    enabled: false,
  });
  const issue = held ?? received;
  const spec = primarySpec(issue);
  const specText = useReferenceQuery(
    spec?.kind === "doc" ? artifactTextQuery(spec.id, undefined) : undefined
  )?.data;
  const markdown = specText !== undefined && "markdown" in specText ? specText.markdown : undefined;
  const sourceTree =
    specText !== undefined && "markdown_tree" in specText ? specText.markdown_tree : undefined;
  const head = useMemo(
    () => sourceTree && treeHead(sourceTree, SPEC_PREVIEW_CHARS, SPEC_PREVIEW_BOUND),
    [sourceTree]
  );
  const [drawn, setDrawn] = useState<{
    answer: typeof specText;
    markdown: string;
    tree: DisplayTree;
  }>();
  useLayoutEffect(() => {
    if (markdown === undefined || markdown.trim() === "") return;
    return renderWithEngine(markdown, head, "space", "text", ({ engine, parsed, pending }) => {
      if (pending) return;
      if (engine !== undefined && parsed !== undefined) {
        const tree =
          head ?? treeHead(parsed.toJSON() as DisplayTree, SPEC_PREVIEW_CHARS, SPEC_PREVIEW_BOUND);
        const excerpt = head === undefined ? engine.draw(tree) : parsed;
        if (excerpt !== undefined) {
          setDrawn({ answer: specText, markdown: engine.serialize(excerpt), tree });
          return;
        }
      }
      const literal = textHead(markdown, SPEC_PREVIEW_CHARS, true);
      setDrawn({
        answer: specText,
        markdown: literal,
        tree: {
          content: [{ content: [{ text: literal, type: "text" }], type: "paragraph" }],
          type: "doc",
        },
      });
    });
  }, [head, markdown, specText]);
  const excerpt = drawn?.answer === specText ? drawn : undefined;
  if (issue === undefined) {
    return <Heading>{shortForm(route)}</Heading>;
  }
  const priority = issuePriority(issue);
  return (
    <>
      <Heading>
        {issue.key}
        <span className={`ml-2 font-normal ${textPrimaryOnSurface}`}>{issue.title}</span>
      </Heading>
      <span className="mt-2 flex flex-wrap items-center gap-2">
        <StatusPill status={issue.status}>{statusText(issue.status)}</StatusPill>
        <PriorityBadge priority={priority} />
        <LabelsInline labels={issue.labels ?? []} />
        {(issue.open_asks ?? []).length === 0 ? null : (
          <span className={`inline-flex items-center gap-1 text-xs ${textMutedOnSurface}`}>
            <Count attention value={(issue.open_asks ?? []).length} />
            open {(issue.open_asks ?? []).length === 1 ? "ask" : "asks"}
          </span>
        )}
      </span>
      {excerpt === undefined || excerpt.markdown.trim() === "" ? null : (
        <Body
          taskComments={WHOLE_TEXT}
          markdown={excerpt.markdown}
          source={documentSourceOf(spec?.id, issue.key)}
          tree={excerpt.tree}
          wholeText
        />
      )}
    </>
  );
}

function documentOwner(route: DispatchReferenceRoute): ReactNode {
  if (route.kind === "agent-artifact") {
    return (
      <>
        agent <AgentName kind="static" sessionId={route.session} storedTitle={undefined} />
      </>
    );
  }
  if (isProjectRoute(route)) {
    return route.project;
  }
  return "key" in route ? route.key : null;
}

function DocumentPreview({ route }: { route: DispatchReferenceRoute }): ReactNode {
  const { artifact, markdown, markdownTree } = useReferenceData(route, { text: true });
  if (artifact === undefined) {
    return <Heading>{shortForm(route)}</Heading>;
  }
  const owner = documentOwner(route);
  const latest = artifact.latest_version;
  return (
    <>
      <Heading>
        <span className={`font-normal ${textMutedOnSurface}`}>{owner} · </span>
        {artifact.name}
      </Heading>
      {latest === null ? null : (
        <span className={`mt-1 block text-xs ${textMutedOnSurface}`}>v{latest}</span>
      )}
      {markdown === undefined || markdown.trim() === "" ? null : (
        <Body
          taskComments={WHOLE_TEXT}
          markdown={markdown}
          source={documentSourceOf(artifact.id, "key" in route ? route.key : undefined)}
          tree={markdownTree}
          wholeText
        />
      )}
    </>
  );
}

const BLOCK_HOLDER_LABELS: Record<BlockItemKind, string> = {
  ask: "Ask",
  comment: "Comment",
  message: "Message",
};

function BlockPreview({ route }: { route: DispatchReferenceRoute }): ReactNode {
  const { block, blockDeletion } = useReferenceData(route, { text: false });
  const artifact = useBlockDocument(route);
  const item = itemOfBlock(route);
  const issue = "key" in route ? route.key : undefined;
  const post =
    item === undefined ? undefined : textSourceOf(item.kind, item.id, issue, undefined, undefined);
  const holder = item === undefined ? artifact?.name : BLOCK_HOLDER_LABELS[item.kind];
  if (block === undefined && blockDeletion !== null) {
    return (
      <>
        <Heading>
          {holder === undefined ? (
            shortForm(route)
          ) : (
            <>
              <span className={`font-normal ${textMutedOnSurface}`}>{documentOwner(route)} · </span>
              {holder}
            </>
          )}
        </Heading>
        <Body
          deleted={blockDeletion}
          markdown=""
          source={post}
          taskComments={EMPTY_CUT}
          tree={undefined}
        />
      </>
    );
  }
  if (holder === undefined || block === undefined) {
    return <Heading>{shortForm(route)}</Heading>;
  }
  const { node } = block;
  const source =
    item === undefined
      ? documentSourceOf(artifact?.id, issue)
      : textSourceOf(
          item.kind,
          item.id,
          issue,
          node.parent?.question_document,
          node.made_by?.length === 1 ? node.made_by[0]?.kind : undefined
        );
  const pin = node.pin;
  const text = blockText(node);
  const textTree = blockTextTree(node);
  const author = item === undefined ? undefined : node.made_by?.[0];
  const unit = item === undefined ? "version" : "revision";
  return (
    <>
      <Heading>
        <span className={`font-normal ${textMutedOnSurface}`}>{documentOwner(route)} · </span>
        {holder}
        {author === undefined ? null : (
          <>
            <span className={`font-normal ${textMutedOnSurface}`}> · </span>
            <AgentName actor={author} kind="static" />
          </>
        )}
        <HeadingEdited at={node.edited_at} deleted={blockDeletion} />
      </Heading>
      {pin === undefined ? null : (
        <span className={`mt-1 block text-xs ${textMutedOnSurface}`}>
          <span className="block">
            {item === undefined ? "Version" : "Revision"} {pin.version}
          </span>
          {pin.state === "saved" ? null : (
            <span className="block">
              {pin.state === "changed"
                ? `Changed in ${unit} ${node.changed_version}`
                : pin.state === "removed"
                  ? `Removed in ${unit} ${pin.removed_version}`
                  : `Unchanged since ${unit} ${pin.version}`}
            </span>
          )}
        </span>
      )}
      {blockDeletion !== null ? (
        <Body
          deleted={blockDeletion}
          markdown=""
          source={post}
          taskComments={EMPTY_CUT}
          tree={undefined}
        />
      ) : text === undefined || text.trim() === "" ? null : (
        <Body
          taskComments={WHOLE_TEXT}
          markdown={text}
          source={source}
          tree={textTree}
          wholeText={targetTextIsWhole(route)}
        />
      )}
    </>
  );
}

function AskPreview({ route }: { route: DispatchReferenceRoute }): ReactNode {
  const { ask } = useReferenceData(route, { text: false });
  if (ask === undefined) {
    return <Heading>{shortForm(route)}</Heading>;
  }
  const options = (ask.ask.options ?? []).length;
  return (
    <>
      <Heading>
        <MarkdownPreview
          taskComments={WHOLE_TEXT}
          lines={2}
          markdown={ask.ask.question}
          source={textSourceOf("ask", ask.ask.id, ask.ask.issue_key, ask.ask.question_document)}
          surface="reference-hover-card-ask"
          tree={ask.ask.question_tree}
          wholeText
        />
      </Heading>
      <span className={`mt-1 block text-xs ${textMutedOnSurface}`}>
        {ask.ask.state}
        {options === 0 ? null : ` · ${options} ${options === 1 ? "option" : "options"}`}
      </span>
    </>
  );
}

function CommentPreview({ route }: { route: DispatchReferenceRoute }): ReactNode {
  const { comment } = useReferenceData(route, { text: false });
  if (comment === undefined) {
    return <Heading>{shortForm(route)}</Heading>;
  }
  return (
    <>
      <Heading>
        <AgentName actor={comment.comment.author} kind="static" />
        <HeadingEdited at={comment.comment.edited_at} deleted={postDeletion(comment.comment)} />
      </Heading>
      <Body
        taskComments={WHOLE_TEXT}
        deleted={postDeletion(comment.comment)}
        markdown={comment.comment.body}
        source={textSourceOf(
          "comment",
          comment.comment.id,
          comment.comment.issue_key,
          comment.comment.question_document,
          comment.comment.author.kind
        )}
        tree={comment.comment.body_tree}
        wholeText
      />
    </>
  );
}

function MessagePreview({ route }: { route: DispatchReferenceRoute }): ReactNode {
  const { message } = useReferenceData(route, { text: false });
  if (message === undefined) {
    return <Heading>{shortForm(route)}</Heading>;
  }
  // Every message is a comment with the same id, so its read is the comment's.
  const post = message.comment;
  return (
    <>
      <Heading>
        <AgentName actor={post.author} kind="static" />
        <HeadingEdited at={post.edited_at} deleted={postDeletion(post)} />
      </Heading>
      <Body
        taskComments={WHOLE_TEXT}
        deleted={postDeletion(post)}
        markdown={post.body}
        source={textSourceOf(
          "comment",
          post.id,
          post.issue_key,
          post.question_document,
          post.author.kind
        )}
        tree={post.body_tree}
        wholeText
      />
    </>
  );
}

function PreviewContent({ route }: { route: DispatchReferenceRoute }): ReactNode {
  switch (referenceTargetKind(route)) {
    case "ask":
      return <AskPreview route={route} />;
    case "comment":
      return <CommentPreview route={route} />;
    case "message":
      return <MessagePreview route={route} />;
    case "document":
      return <DocumentPreview route={route} />;
    case "block":
      return <BlockPreview route={route} />;
    case "issue":
      return <IssuePreview route={route} />;
  }
}

const VIEWPORT_MARGIN_PX = 8;
const ANCHOR_GAP_PX = 6;

function PreviewCard({ target }: { target: PreviewTarget }): ReactNode {
  const element = useRef<HTMLDivElement>(null);
  const href = useReferenceHref(target.route);
  useLayoutEffect(() => {
    const node = element.current;
    if (node === null) {
      return;
    }
    const rect = target.anchor.getBoundingClientRect();
    const height = node.offsetHeight;
    const width = node.offsetWidth;
    const below = rect.bottom + ANCHOR_GAP_PX;
    const above = rect.top - ANCHOR_GAP_PX - height;
    const top =
      below + height <= window.innerHeight - VIEWPORT_MARGIN_PX || above < VIEWPORT_MARGIN_PX
        ? below
        : above;
    const left = Math.max(
      VIEWPORT_MARGIN_PX,
      Math.min(rect.left, window.innerWidth - width - VIEWPORT_MARGIN_PX)
    );
    node.style.top = `${top}px`;
    node.style.left = `${left}px`;
  });
  return (
    <div
      className={`fixed top-0 left-0 ${floatLayer("preview", target.anchor)} w-80 max-w-[calc(100vw-1rem)] rounded-lg border p-3 text-sm shadow-lg ${card}`}
      id={REF_PREVIEW_CARD_ID}
      ref={element}
      role="tooltip"
    >
      {}
      <ReferenceHostIs host="control">
        {href === undefined ? (
          <PreviewContent route={target.route} />
        ) : (
          <WorkspaceLink className="block" tabIndex={-1} to={href}>
            <PreviewContent route={target.route} />
          </WorkspaceLink>
        )}
      </ReferenceHostIs>
    </div>
  );
}

export function RefPreviewHost(_props: { surface?: DispatchReadingSurface }): ReactNode {
  const current = useSyncExternalStore(preview.subscribe, preview.get);
  const queryClient = useQueryClient();

  useEffect(() => {
    const detachTriggers = attachTriggers();
    const onKeyDown = (event: KeyboardEvent) => {
      if (inputMethodKey(event)) return;
      const anchor = anchorWhileOpen(preview.get());
      if (event.key === "Escape" && anchor !== undefined) {
        const part = document.activeElement?.closest(`[${PANEL_ATTRIBUTE}]`) ?? null;
        if (part !== null && !part.contains(anchor)) return;
        const outlineLink =
          event.target instanceof Element &&
          event.target.closest("[data-outline-row-mode] a[href]") !== null;
        if (!outlineLink) {
          event.preventDefault();
          event.stopPropagation();
        }
        closeRefPreview();
        dismissed.add(anchor);
      }
    };
    const onScroll = (event: Event) => {
      const anchor = anchorWhileOpen(preview.get());
      if (anchor === undefined) {
        return;
      }
      if (
        document.activeElement === anchor ||
        event.timeStamp - lastInputAt > READER_INPUT_GRACE_MS
      ) {
        refPreview.reposition();
      } else {
        closeRefPreview();
      }
    };
    document.addEventListener("keydown", onKeyDown, true);
    window.addEventListener("click", closeRefPreview);
    document.addEventListener("scroll", onScroll, { capture: true, passive: true });
    return () => {
      detachTriggers();
      document.removeEventListener("keydown", onKeyDown, true);
      window.removeEventListener("click", closeRefPreview);
      document.removeEventListener("scroll", onScroll, { capture: true });
      closeRefPreview();
    };
  }, []);

  const target = current?.target;
  useEffect(() => {
    if (target === undefined) {
      return;
    }
    prefetchReference(queryClient, target.route);
    const observer = new MutationObserver(() => {
      if (!target.anchor.isConnected) {
        closeRefPreview();
      }
    });
    observer.observe(document.body, { childList: true, subtree: true });
    return () => observer.disconnect();
  }, [queryClient, target]);

  const openAnchor = anchorWhileOpen(current);
  useEffect(() => {
    if (openAnchor === undefined) {
      return;
    }
    const previous = openAnchor.getAttribute("aria-describedby");
    openAnchor.setAttribute("aria-describedby", REF_PREVIEW_CARD_ID);
    return () => {
      if (previous === null) {
        openAnchor.removeAttribute("aria-describedby");
      } else {
        openAnchor.setAttribute("aria-describedby", previous);
      }
    };
  }, [openAnchor]);

  if (current?.phase !== "open") {
    return null;
  }
  return createPortal(<PreviewCard target={current.target} />, document.body);
}
