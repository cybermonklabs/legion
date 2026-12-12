import { CopyButton } from "@legion/design/components/CopyButton";
import { PanelPopup, PanelRoot } from "@legion/design/components/PanelTrigger";
import { useTooltips } from "@legion/design/components/surface";
import { menuRule } from "@legion/design/theme/classes";
import { borderDefault, card, textMutedOnSurface } from "@legion/design/theme/shell-classes";
import type { ReactNode } from "react";
import type { Actor, Ask, AskRead } from "../../api/types";
import { pageHairBg, pageHairBorder, pagePaperBg } from "../../theme/classes";
import { pageQuietText } from "../../theme/shell-classes";
import { AskRecipients } from "../inbox/AskRecipients";
import { type AgentText, useAgentText } from "../refs/AgentName";
import { ASK_CARD_WORDS, ASK_LINE_WORDS } from "./ask-body-words";

/**
 * Each colour the asker's elements draw inside `NoTooltips`, the new issue page's: the copy
 * handles the quiet grey, and the popover the asker's name opens the page's paper inside its
 * hairline rule, a hairline between its parts. They stand in this table, not beside `main`'s
 * classes, for the reason the ask body's own table gives (`ON_PAGE` in `AskBody.tsx`).
 */
const ON_PAGE = {
  frame: `${pageHairBorder} ${pagePaperBg}`,
  quiet: pageQuietText,
  rule: pageHairBg,
} as const;

/** The asker's whole label, as its name's tooltip and its popover's name say it: a block ask the
 *  server indexed with no pending author reads as "asked", and a session's label also carries
 *  its full id, since an untitled session's name is the short form `session:<8>…` that sessions
 *  started in the same minute share. */
export function askerTitle(author: Actor, agentText: AgentText): string {
  if (author.id === "") return ASK_LINE_WORDS.asked;
  return author.kind === "session"
    ? `${agentText.label(author)} · ${author.id}`
    : agentText.label(author);
}

/**
 * The asker's disclosure, around the header whose asker's name is its trigger (`AskHeader`, by
 * `PersonValue.disclosure`): it opens the session's copy handles and every session the answer
 * reaches. The body keeps whether the popover is open.
 */
export function AskAsker({
  ask,
  children,
  onOpenChange,
  open,
  thread,
}: {
  /** The ask the body draws (`AskAnswerForm.displayedAsk`). */
  ask: Ask;
  /** What holds the asker's name, the disclosure's trigger: the ask's header. */
  children: ReactNode;
  onOpenChange: (open: boolean) => void;
  open: boolean;
  /** The ask's thread read, which names whom the answer reaches. */
  thread: AskRead | undefined;
}): ReactNode {
  const tooltips = useTooltips();
  const agentText = useAgentText();
  const sessionAuthor = ask.author.kind === "session" ? ask.author : undefined;
  // The copy handles' values: the title the session stamped, as the clipboard has always had it.
  const sessionTitle = sessionAuthor?.origin?.session_title?.trim();
  const tmuxTarget = sessionAuthor?.origin?.tmux;
  // What a reader wants perhaps once a week, one click away behind the asker's chevron: the
  // session's own handles - its ID, its title, its tmux target - and every session a person's
  // answer and replies reach, each of which the reader can take off the ask.
  const askerPanel = (
    <>
      {sessionAuthor === undefined ? null : (
        <div
          className={`flex flex-wrap items-center gap-x-3 gap-y-1 type-meta ${tooltips ? textMutedOnSurface : ON_PAGE.quiet}`}
        >
          <CopyButton value={sessionAuthor.id} what={ASK_CARD_WORDS.copy_id_what}>
            {ASK_CARD_WORDS.copy_id}
          </CopyButton>
          {sessionTitle === undefined || sessionTitle === "" ? null : (
            <CopyButton value={sessionTitle} what={ASK_CARD_WORDS.copy_title_what}>
              {ASK_CARD_WORDS.copy_title}
            </CopyButton>
          )}
          {tmuxTarget === undefined ? null : (
            <CopyButton value={tmuxTarget} what={ASK_CARD_WORDS.copy_tmux_what}>
              {tmuxTarget}
            </CopyButton>
          )}
        </div>
      )}
      {sessionAuthor === undefined ? null : (
        <div aria-hidden="true" className={`h-px ${tooltips ? menuRule : ON_PAGE.rule}`} />
      )}
      <AskRecipients
        askId={ask.id}
        claimant={thread?.claimant ?? null}
        followers={thread?.followers ?? []}
        owner={ask}
        route={thread?.route ?? null}
        routeHolder={thread?.route_holder ?? null}
        routeStatus={thread?.route_status ?? null}
      />
    </>
  );
  return (
    <PanelRoot onOpenChange={onOpenChange} open={open}>
      {children}
      <PanelPopup
        className={`z-popup flex w-80 flex-col gap-3 rounded-card border p-3 shadow-lg outline-none ${tooltips ? `${card} ${borderDefault}` : ON_PAGE.frame}`}
        // Inside `NoTooltips` the popover is named by the asker's name as the body draws it, so a
        // session nothing names is An agent there too; its id is the copy's own name.
        label={tooltips ? askerTitle(ask.author, agentText) : agentText.author(ask.author)}
      >
        {askerPanel}
      </PanelPopup>
    </PanelRoot>
  );
}
