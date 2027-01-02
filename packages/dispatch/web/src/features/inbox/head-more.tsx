import type { CardHeaderMore, CardHeaderNote } from "@legion/design/compositions";
import { Button, PaletteScope } from "@legion/design/ui";
import {
  type ComponentProps,
  type ReactNode,
  type RefObject,
  useContext,
  useEffect,
  useRef,
  useState,
} from "react";

import type { MoreRowProps } from "../../components/BarAction";
import { firstFocusableIn } from "../../components/focus-place";
import {
  type MenuSection,
  type MoreMenuFacts,
  MorePanel,
  useMoreMenu,
} from "../../components/MoreMenu";
import { observeStrip } from "../../hooks/observe-strip";
import { useCopyFeedback } from "../../hooks/useCopyFeedback";
import { ReviewsDialog } from "../doc/ApprovalChip";
import { buildDispatchReference, type DispatchReferenceRoute } from "../refs/routes";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import { type AssignFacts, useAssignRow } from "./AssignToMe";
import { HeadMenuSectionContext, useHeadPin } from "./head-acts";

const GIVES_WAY = ["assign", "pin"] as const;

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

export interface HeadMoreFacts {
  readonly askId?: string;
  readonly label: string;
  readonly namesQuestion: boolean;
  readonly onNextChange?: (() => void) | undefined;
  readonly onShowInDocument?: (() => void) | undefined;
  readonly onSkipToAnswer?: (() => void) | undefined;
  readonly openPage: string | undefined;
  readonly reference: DispatchReferenceRoute | undefined;
  readonly reviews?: { readonly artifactId: string; readonly issueKey: string | null } | undefined;
  readonly sectionOf?: string | undefined;
  readonly sessionAuthor:
    | { readonly id: string; readonly title?: string; readonly tmux?: string }
    | undefined;
}

interface HeadHung {
  readonly copyReference: { readonly press: () => void; readonly reference: string } | undefined;
  readonly menu: MoreMenuFacts;
  readonly openPage: string | undefined;
  readonly owner: RefObject<HTMLAnchorElement | null>;
  readonly reviews: ComponentProps<typeof ReviewsDialog> | undefined;
}

export function HeadMoreHung({ hung }: { readonly hung: HeadHung | undefined }): ReactNode {
  if (hung === undefined) return null;
  const { copyReference, menu, openPage, owner, reviews } = hung;
  return (
    <>
      <PaletteScope name="page">
        <MorePanel menu={menu} />
      </PaletteScope>
      <span hidden>
        {openPage === undefined ? null : (
          <WorkspaceLink data-inbox-owner="" ref={owner} to={openPage}>
            Open page
          </WorkspaceLink>
        )}
        {copyReference === undefined ? null : (
          <span data-copy-ref={copyReference.reference}>
            <Button onClick={copyReference.press}>Copy reference</Button>
          </span>
        )}
      </span>
      {reviews === undefined ? null : <ReviewsDialog {...reviews} />}
    </>
  );
}

export function useHeadMore({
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
  reviews,
  sectionOf,
  sessionAuthor,
}: HeadMoreFacts & {
  readonly acts: string | undefined;
  readonly assign: AssignFacts | undefined;
}): {
  readonly hung: HeadHung | undefined;
  readonly more: CardHeaderMore | undefined;
  readonly note: CardHeaderNote | undefined;
} {
  const [reviewsOpen, setReviewsOpen] = useState(false);
  const [open, setOpen] = useState(false);
  const [away, setAway] = useState<readonly GivenWay[]>([]);
  const [copied, setCopied] = useState("");
  const { copy, reset, status } = useCopyFeedback();
  const owner = useRef<HTMLAnchorElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const menuSection = useContext(HeadMenuSectionContext);
  const pin = useHeadPin(acts);
  const close = () => setOpen(false);
  useEffect(() => {
    const head = headControls(trigger.current);
    if (!open || head === null) return;
    return observeStrip(head, () => setAway(awayFrom(head)), { childList: true, subtree: true });
  }, [open]);
  const section = sectionOf === undefined ? null : menuSection(sectionOf, close);
  const assignRow = useAssignRow(assign, open ? close : undefined);
  const copyRow = (words: string, what: string, text: string): MoreRowProps => {
    const name = `Copy ${what} ${text}`;
    return {
      copied: copied === name ? status : "idle",
      label: words,
      name,
      onPress: () => {
        reset();
        setCopied(name);
        copy(text);
      },
      stays: true,
    };
  };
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
        const answer = answerControlNear(trigger.current, askId);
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
  const drawn = rows.length > 0;
  if (!drawn && open) setOpen(false);
  const name = namesQuestion ? `More for ${label}` : "More";
  const { button, menu } = useMoreMenu({
    actions: rows,
    name,
    onOpenChange: (next) => {
      if (next) setAway(awayFrom(headControls(trigger.current)));
      setOpen(next);
    },
    open: open && drawn,
    trigger,
  });
  if (!drawn) return { hung: undefined, more: undefined, note: undefined };
  return {
    hung: {
      copyReference:
        reference === undefined || copyReference === undefined
          ? undefined
          : {
              press: () => copyReference.onPress(),
              reference: buildDispatchReference(reference),
            },
      menu,
      openPage,
      owner,
      reviews:
        reviews === undefined || !reviewsOpen
          ? undefined
          : {
              artifactId: reviews.artifactId,
              issueKey: reviews.issueKey,
              onClose: () => setReviewsOpen(false),
              restoreFocusTo: () => trigger.current,
            },
    },
    more: { button, copied: !open && status === "copied", name },
    note:
      open || typeof status !== "object"
        ? undefined
        : { id: "copy", kind: "uncopied", text: status.failed },
  };
}
