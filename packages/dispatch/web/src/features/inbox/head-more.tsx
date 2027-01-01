import { Button } from "@legion/design/ui";
import { type ReactNode, useContext, useRef, useState } from "react";
import { createPortal } from "react-dom";

import type { MoreRowProps } from "../../components/BarAction";
import { CopyNote } from "../../components/CopyNote";
import { firstFocusableIn } from "../../components/focus-place";
import { type MenuSection, MoreMenu, type MoreMenuActions } from "../../components/MoreMenu";
import { useCopyFeedback } from "../../hooks/useCopyFeedback";
import { pageHairBorder, pagePaperBg } from "../../theme/classes";
import { ReviewsDialog } from "../doc/ApprovalChip";
import { buildDispatchReference, type DispatchReferenceRoute } from "../refs/routes";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import { type AssignFacts, useAssignRow } from "./AssignToMe";
import { HeadMenuSectionContext, useHeadPin } from "./head-acts";

const GIVES_WAY = ["assign", "pin"] as const;

type GivenWay = (typeof GIVES_WAY)[number];

function answerControlNear(
  from: HTMLElement | null,
  askId: string | undefined
): HTMLElement | undefined {
  if (from === null || askId === undefined) return undefined;
  const selector = `form[data-ask-answer-form="${CSS.escape(askId)}"]`;
  for (let box = from.parentElement; box !== null; box = box.parentElement) {
    const form = box.querySelector(selector);
    if (form === null) continue;
    return (
      firstFocusableIn(
        box,
        (control) => form.id !== "" && control.getAttribute("form") === form.id
      ) ?? firstFocusableIn(form, () => true)
    );
  }
  return undefined;
}

export function AskMoreMenu({
  acts,
  askId,
  assign,
  label,
  namesQuestion,
  onNextChange,
  onShowInDocument,
  onSkipToAnswer,
  openPage,
  reference,
  refusalIn = null,
  reviews,
  sectionOf,
  sessionAuthor,
}: {
  acts?: string | undefined;
  askId?: string;
  assign?: AssignFacts | undefined;
  label: string;
  namesQuestion: boolean;
  onNextChange?: () => void;
  onShowInDocument?: () => void;
  onSkipToAnswer?: () => void;
  openPage: string | undefined;
  reference: DispatchReferenceRoute | undefined;
  refusalIn?: HTMLElement | null;
  reviews?: { readonly artifactId: string; readonly issueKey: string | null } | undefined;
  sectionOf?: string | undefined;
  sessionAuthor: { id: string; title?: string; tmux?: string } | undefined;
}): ReactNode {
  const [reviewsOpen, setReviewsOpen] = useState(false);
  const [open, setOpen] = useState(false);
  const [away, setAway] = useState<readonly GivenWay[]>([]);
  const [copied, setCopied] = useState("");
  const { copy, status } = useCopyFeedback();
  const box = useRef<HTMLSpanElement>(null);
  const menu = useRef<MoreMenuActions>(null);
  const shown = useRef(false);
  const menuSection = useContext(HeadMenuSectionContext);
  const pin = useHeadPin(acts);
  const close = () => menu.current?.close();
  const section =
    sectionOf === undefined
      ? null
      : menuSection(sectionOf, () => {
          if (shown.current) close();
        });
  const assignRow = useAssignRow(assign, open ? close : undefined);
  const copyRow = (words: string, what: string, text: string): MoreRowProps => ({
    copied: copied === text ? status : "idle",
    label: words,
    name: `Copy ${what} ${text}`,
    onPress: () => {
      setCopied(text);
      copy(text);
    },
    stays: true,
  });
  const failed = typeof status === "object";
  const copyReference =
    reference === undefined
      ? undefined
      : copyRow("Copy reference", "reference", buildDispatchReference(reference));
  const pinRow: MoreRowProps | undefined =
    pin === null ? undefined : { label: pin.pinned ? "Unpin" : "Pin", onPress: pin.toggle };
  const rows: readonly (MoreRowProps | MenuSection)[] = [
    open && !away.includes("assign") ? undefined : assignRow,
    open && !away.includes("pin") ? undefined : pinRow,
    section === null ? undefined : { children: section, id: "section", kind: "section" as const },
    onSkipToAnswer && {
      label: "Skip to the answer",
      onPress: () => {
        const answer = answerControlNear(box.current, askId);
        onSkipToAnswer();
        answer?.scrollIntoView({ block: "center" });
        answer?.focus({ preventScroll: true });
      },
    },
    onShowInDocument && { label: "Show in the document", onPress: onShowInDocument },
    onNextChange && { label: "Next change", onPress: onNextChange },
    openPage === undefined
      ? undefined
      : { label: "Open page", link: <WorkspaceLink to={openPage} />, onPress: () => {} },
    reviews && {
      label: "Reviews",
      onPress: () => setReviewsOpen(true),
      opens: "dialog" as const,
    },
    copyReference,
    sessionAuthor && copyRow("Copy ID", "session ID", sessionAuthor.id),
    sessionAuthor?.title === undefined
      ? undefined
      : copyRow("Copy title", "session title", sessionAuthor.title),
    sessionAuthor?.tmux === undefined
      ? undefined
      : {
          ...copyRow(sessionAuthor.tmux, "tmux target", sessionAuthor.tmux),
          children: <code className="font-mono">{sessionAuthor.tmux}</code>,
        },
  ].filter((row) => row !== undefined);
  if (rows.length === 0) return null;
  const name = namesQuestion ? `More for ${label}` : "More";
  return (
    <span
      className="relative inline-flex [&>button]:h-7 [&>button]:w-8 pointer-coarse:[&>button]:h-9 ask-tight:[&>button]:w-7 @max-[14rem]/askhead:pointer-fine:[&>button]:w-6"
      ref={box}
    >
      <MoreMenu
        actions={rows}
        actionsRef={menu}
        name={name}
        onOpenChange={(next) => {
          shown.current = next;
          setOpen(next);
          if (!next) return;
          const head = box.current?.closest("[data-ask-head-controls]");
          setAway(
            GIVES_WAY.filter(
              (part) => !head?.querySelector(`[data-head-${part}]`)?.getClientRects().length
            )
          );
        }}
        place="head"
      />
      <span hidden>
        {openPage === undefined ? null : (
          <WorkspaceLink data-inbox-owner="" to={openPage}>
            Open page
          </WorkspaceLink>
        )}
        {reference === undefined || copyReference === undefined ? null : (
          <span data-copy-ref={buildDispatchReference(reference)}>
            <Button onClick={() => copyReference.onPress()}>Copy reference</Button>
          </span>
        )}
      </span>
      <span
        aria-label="Reference copy status"
        // biome-ignore lint/plugin/literal-style: the head's lasting notes keep the card's own layer (z-30); main's dialogs (DeclineControl, ComposeDialog, ShortcutHelp) stand at z-40 and z-50, so --layer-popup (400) would draw this note over them
        className={`absolute top-full right-0 z-30 mt-1 rounded-md border px-2 py-1 text-xs whitespace-nowrap empty:hidden ${pageHairBorder} ${pagePaperBg}`}
        data-ask-copy-status=""
        role="status"
      >
        {open || (failed && refusalIn !== null) ? null : <CopyNote seen status={status} />}
      </span>
      {open || !failed || refusalIn === null
        ? null
        : createPortal(<CopyNote status={status} />, refusalIn)}
      {reviews === undefined || !reviewsOpen ? null : (
        <ReviewsDialog
          artifactId={reviews.artifactId}
          issueKey={reviews.issueKey}
          onClose={() => setReviewsOpen(false)}
          restoreFocusTo={() => box.current?.querySelector<HTMLElement>("[data-ask-more]") ?? null}
        />
      )}
    </span>
  );
}
