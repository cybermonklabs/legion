import type { MyReplyRow } from "@legion/contracts";
import { Button, CopyResult, useCopy, useCopyHeard } from "@legion/design/ui";
import { type ReactNode, useContext, useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

import type { MoreRowProps } from "../../components/BarAction";
import { firstFocusableIn } from "../../components/focus-place";
import { type MenuSection, MoreMenu } from "../../components/MoreMenu";
import { PagePalette } from "../../components/tooltips";
import { observeStrip } from "../../hooks/observe-strip";
import { pageHairBorder, pagePaperBg } from "../../theme/classes";
import { ReviewsDialog } from "../doc/ApprovalChip";
import { buildDispatchReference, type DispatchReferenceRoute } from "../refs/routes";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import { type AssignFacts, useAssignRow } from "./AssignToMe";
import { useMuteRow } from "./DismissControl";
import { HeadMenuSectionContext, useHeadPin } from "./head-acts";

const GIVES_WAY = ["assign", "mute", "pin"] as const;

type GivenWay = (typeof GIVES_WAY)[number];

function headControls(more: HTMLElement | null): HTMLElement | null {
  return more?.closest<HTMLElement>("[data-ask-head-controls]") ?? null;
}

function awayFrom(head: HTMLElement | null): readonly GivenWay[] {
  return GIVES_WAY.filter(
    (part) => !head?.querySelector(`[data-head-${part}]`)?.getClientRects().length
  );
}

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
  mute,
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
  mute?: MyReplyRow | undefined;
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
  const { copy, reset, state, status } = useCopy();
  useCopyHeard(state);
  const box = useRef<HTMLSpanElement>(null);
  const owner = useRef<HTMLAnchorElement>(null);
  const menuSection = useContext(HeadMenuSectionContext);
  const pin = useHeadPin(acts);
  const close = () => setOpen(false);
  useEffect(() => {
    const head = headControls(box.current);
    if (!open || head === null) return;
    return observeStrip(head, () => setAway(awayFrom(head)), { childList: true, subtree: true });
  }, [open]);
  const section = sectionOf === undefined ? null : menuSection(sectionOf, close);
  const assignRow = useAssignRow(assign, open ? close : undefined);
  const { reads: muteReads, row: muteRow } = useMuteRow(mute);
  const copyRow = (words: string, what: string, text: string): MoreRowProps => {
    const name = `Copy ${what} ${text}`;
    return {
      copied: copied === name ? state : { pending: false, status: "idle" },
      label: words,
      name,
      onPress: () => {
        if (copied !== name) reset();
        setCopied(name);
        copy(text);
      },
      stays: true,
    };
  };
  const refusal = status === "failed" ? refusalIn : null;
  const note = (className = "") =>
    open || status === "idle" ? null : (
      <PagePalette>
        <CopyResult className={className} state={state} />
      </PagePalette>
    );
  const copyReference =
    reference === undefined
      ? undefined
      : copyRow("Copy reference", "reference", buildDispatchReference(reference));
  const pinRow: MoreRowProps | undefined =
    pin === null ? undefined : { label: pin.pinned ? "Unpin" : "Pin", onPress: pin.toggle };
  const rows: readonly (MoreRowProps | MenuSection)[] = [
    open && !away.includes("assign") ? undefined : assignRow,
    open && !away.includes("mute") ? undefined : muteRow,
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
      : { href: openPage, label: "Open page", onPress: () => owner.current?.click() },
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
  if (rows.length === 0) {
    if (open) setOpen(false);
    return null;
  }
  const name = namesQuestion ? `More for ${label}` : "More";
  return (
    <span
      className="relative inline-flex [&>button]:h-7 [&>button]:w-8 pointer-coarse:[&>button]:h-9 ask-tight:[&>button]:w-7 @max-[14rem]/askhead:pointer-fine:[&>button]:w-6"
      ref={box}
    >
      {muteReads}
      <MoreMenu
        actions={rows}
        name={name}
        onOpenChange={(next) => {
          if (next) setAway(awayFrom(headControls(box.current)));
          setOpen(next);
        }}
        open={open}
        place="head"
      />
      <span hidden>
        {openPage === undefined ? null : (
          <WorkspaceLink data-inbox-owner="" ref={owner} to={openPage}>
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
        // biome-ignore lint/plugin/literal-style: the head's lasting notes keep the card's own layer (z-30); the issue's Details and Contents still open at z-40 and z-50, so --layer-popup (400) would draw this note over them
        className={`absolute top-full right-0 z-30 mt-1 rounded-md border px-2 py-1 text-xs whitespace-nowrap empty:hidden ${pageHairBorder} ${pagePaperBg}`}
        data-ask-copy-status=""
      >
        {refusal === null ? note() : null}
      </span>
      {refusal === null ? null : createPortal(note("wrap-anywhere"), refusal)}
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
