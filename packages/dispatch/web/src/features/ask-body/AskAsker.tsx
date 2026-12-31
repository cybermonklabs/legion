import type { ReactNode } from "react";

import type { Ask, AskRead } from "../../api/types";
import { CopyButton } from "../../components/CopyButton";
import { ChevronIcon } from "../../components/DisclosureToggle";
import { PanelTrigger } from "../../components/PanelTrigger";
import { useTooltips } from "../../components/tooltips";
import { menuRule, pageHairBg, pageHairBorder, pagePaperBg } from "../../theme/classes";
import {
  borderDefault,
  card,
  pageQuietText,
  textMutedHoverToSecondary,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { AskRecipients } from "../inbox/AskRecipients";
import { useAgentText } from "../refs/AgentName";
import { ASK_CARD_WORDS, ASK_LINE_WORDS } from "./ask-body-words";

const ON_PAGE = {
  frame: `${pageHairBorder} ${pagePaperBg}`,
  quiet: pageQuietText,
  quietAct: `${pageQuietText} hover:text-page-muted`,
  rule: pageHairBg,
} as const;

export function AskAsker({
  ask,
  children,
  onOpenChange,
  open,
  thread,
}: {
  ask: Ask;
  children: ReactNode;
  onOpenChange: (open: boolean) => void;
  open: boolean;
  thread: AskRead | undefined;
}): ReactNode {
  const tooltips = useTooltips();
  const agentText = useAgentText(ask.author);
  const sessionAuthor = ask.author.kind === "session" ? ask.author : undefined;
  const askerTitle =
    ask.author.id === ""
      ? ASK_LINE_WORDS.asked
      : sessionAuthor === undefined
        ? agentText.label(ask.author)
        : `${agentText.label(sessionAuthor)} · ${sessionAuthor.id}`;
  const sessionTitle = sessionAuthor?.origin?.session_title?.trim();
  const tmuxTarget = sessionAuthor?.origin?.tmux;
  const askerPanel = (
    <>
      {sessionAuthor === undefined ? null : (
        <div
          className={`flex flex-wrap items-center gap-x-3 gap-y-1 text-xs ${tooltips ? textMutedOnSurface : ON_PAGE.quiet}`}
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
              <code className="font-mono">{tmuxTarget}</code>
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
    <PanelTrigger
      appearance={{
        className: `flex min-w-0 items-center gap-1 ${tooltips ? textMutedHoverToSecondary : ON_PAGE.quietAct}`,
        kind: "class",
      }}
      label={
        <>
          {children}
          <ChevronIcon expanded={open} />
        </>
      }
      onOpenChange={onOpenChange}
      open={open}
      // biome-ignore lint/plugin/literal-style: this layer is the panel's own, below every design layer: a preview of a name in the panel lies over it
      panelClassName={`z-50 flex w-80 flex-col gap-3 overflow-y-auto rounded-lg border p-3 shadow-lg outline-none ${tooltips ? `${card} ${borderDefault}` : ON_PAGE.frame}`}
      panelLabel={tooltips ? askerTitle : agentText.author(ask.author)}
    >
      {() => askerPanel}
    </PanelTrigger>
  );
}
