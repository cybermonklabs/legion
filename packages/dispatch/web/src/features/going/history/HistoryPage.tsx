import type { GoingConversation, GoingConversationRead } from "@legion/contracts/dispatch-api-v2";
import { Button, Field, Input } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type KeyboardEvent, type ReactNode, useEffect, useRef, useState } from "react";
import { Link, useParams } from "react-router-dom";

import { ApiError } from "../../../api/client";
import { whoAmIQuery } from "../../../api/queries";
import { EmptyState } from "../../../components/EmptyState";
import { LoadingSkeleton } from "../../../components/LoadingSkeleton";
import { Timestamp } from "../../../components/list/age";
import { QueryError } from "../../../components/QueryError";
import {
  badgeHigh,
  badgeLow,
  badgeMed,
  calloutSuccessBg,
  calloutSuccessText,
  textMutedOnCanvas,
  textPrimaryOnSurface,
} from "../../../theme/classes";
import {
  badgeBlocking,
  borderDefault,
  card,
  dangerText,
  linkHoverText,
  linkText,
  textMutedOnSurface,
  textPrimaryOnCanvas,
  textSecondaryOnSurface,
} from "../../../theme/shell-classes";
import { useDocumentTitle } from "../../shell/useDocumentTitle";
import { keepAtSide } from "../panel/panel-store";
import { preloadSidePanel } from "../panel/side-panel-loader";
import { loadRunView, useRunView } from "../plan-card/run-view-store";
import { restingModel } from "../plan-card/usePlanBar";
import { useRun } from "../plan-card/useRun";
import { levelWords } from "../run-states";
import {
  type ConversationState,
  conversationLine,
  conversationPlace,
  conversationQuery,
  conversationState,
  conversationsQuery,
  type DayGroup,
  dayGroup,
  STATE_WORDS,
} from "./conversations";
import {
  CONVERSATION_GONE,
  CONVERSATION_NOT_LOADED,
  conversationPath,
  HISTORY_EMPTY,
  HISTORY_KEPT,
  HISTORY_LEAD,
  HISTORY_NOT_LOADED,
  HISTORY_PATH,
  HISTORY_TITLE,
} from "./history-route";

const STATE_TONE: Readonly<Record<ConversationState, { bg: string; text: string }>> = {
  done: { bg: calloutSuccessBg, text: calloutSuccessText },
  failed: badgeBlocking,
  running: badgeMed,
  stopped: badgeLow,
  stopped_bound: badgeHigh,
  waits: badgeHigh,
};

function StateChip({ state }: { readonly state: ConversationState }): ReactNode {
  const tone = STATE_TONE[state];
  return (
    <span
      className={`inline-flex shrink-0 items-center rounded-full px-2 py-0.5 text-xs ${tone.bg} ${tone.text}`}
      data-conversation-state={state}
    >
      {STATE_WORDS[state]}
    </span>
  );
}

function ConversationRow({
  conversation,
}: {
  readonly conversation: GoingConversation;
}): ReactNode {
  const state = conversationState(conversation);
  const place = conversationPlace(conversation.context);
  const line = conversationLine(conversation);
  return (
    <li className={`border-b last:border-b-0 ${borderDefault}`} data-conversation={conversation.id}>
      <Link
        className="flex min-w-0 flex-col gap-1 px-4 py-3 hover:bg-surface-muted"
        data-conversation-link=""
        to={conversationPath(conversation.id)}
      >
        <span className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
          <span
            className={`min-w-[min(100%,16rem)] flex-1 text-sm font-medium ${textPrimaryOnSurface}`}
            data-conversation-title=""
          >
            {conversation.title}
          </span>
          <StateChip state={state} />
          {place === undefined ? null : (
            <span className={`shrink-0 text-xs ${textMutedOnSurface}`}>{place}</span>
          )}
          <span className={`shrink-0 text-xs ${textMutedOnSurface}`}>
            {levelWords(conversation.level) ?? conversation.level}
          </span>
          <span className={`shrink-0 text-xs ${textMutedOnSurface}`}>
            <Timestamp at={conversation.at} />
          </span>
        </span>
        {line === undefined ? null : (
          <span className={`min-w-0 text-xs ${textSecondaryOnSurface}`}>{line}</span>
        )}
      </Link>
    </li>
  );
}

const DAY_GROUPS: readonly DayGroup[] = ["Today", "Yesterday", "This week", "Earlier"];

function walkRows(event: KeyboardEvent<HTMLElement>): void {
  if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return;
  const stops = [
    ...event.currentTarget.querySelectorAll<HTMLElement>(
      "input[type='search'], [data-conversation-link]"
    ),
  ];
  const at = stops.findIndex((stop) => stop === document.activeElement);
  if (at === -1) return;
  const next = stops[event.key === "ArrowDown" ? Math.min(at + 1, stops.length - 1) : at - 1];
  if (next === undefined) return;
  event.preventDefault();
  next.focus();
}

function ConversationGroups({
  items,
}: {
  readonly items: readonly GoingConversation[];
}): ReactNode {
  const now = new Date();
  return DAY_GROUPS.map((group) => {
    const held = items.filter((conversation) => dayGroup(conversation.at, now) === group);
    if (held.length === 0) return null;
    return (
      <section aria-label={group} className="mb-5 last:mb-0" key={group}>
        <h2 className={`mb-2 text-xs font-semibold ${textMutedOnCanvas}`}>{group}</h2>
        <ul className={`overflow-hidden rounded-lg border ${card} ${borderDefault}`}>
          {held.map((conversation) => (
            <ConversationRow conversation={conversation} key={conversation.id} />
          ))}
        </ul>
      </section>
    );
  });
}

function ConversationList(): ReactNode {
  const read = useQuery(conversationsQuery(0));
  const items = read.data?.items ?? [];
  const [filter, setFilter] = useState("");
  const words = filter.trim().toLowerCase();
  const shown =
    words === ""
      ? items
      : items.filter((conversation) => conversation.title.toLowerCase().includes(words));
  return (
    <section aria-label={HISTORY_TITLE} data-testid="command-bar-history" onKeyDown={walkRows}>
      <header className={`mb-5 border-b pb-4 ${borderDefault}`}>
        <h1 className={`text-[22px] font-semibold tracking-tight ${textPrimaryOnCanvas}`}>
          {HISTORY_TITLE}
        </h1>
        <p className={`mt-1 text-sm ${textMutedOnCanvas}`}>
          {HISTORY_LEAD} {HISTORY_KEPT}
        </p>
      </header>
      {read.isPending ? (
        <LoadingSkeleton label="Loading your command-bar conversations" />
      ) : read.isError && read.data === undefined ? (
        <QueryError
          message={HISTORY_NOT_LOADED}
          onRetry={() => {
            void read.refetch();
          }}
          retrying={read.isFetching}
        />
      ) : items.length === 0 ? (
        <EmptyState label="Command bar history empty state" message={HISTORY_EMPTY} />
      ) : (
        <>
          <div className="mb-4">
            <Field label="Filter conversations" labelHidden>
              <Input
                onChange={(event) => setFilter(event.target.value)}
                placeholder="Filter conversations"
                type="search"
                value={filter}
              />
            </Field>
          </div>
          {shown.length === 0 ? (
            <p className={`text-sm ${textMutedOnCanvas}`}>
              No conversation matches “{filter.trim()}”.
            </p>
          ) : (
            <ConversationGroups items={shown} />
          )}
        </>
      )}
    </section>
  );
}

function HistoryTurn({
  id,
  login,
  newest,
}: {
  readonly id: string;
  readonly login: string | undefined;
  readonly newest: boolean;
}): ReactNode {
  const live = useRun(id, login);
  const viewRef = useRef<HTMLDivElement>(null);
  const runView = useRunView();
  if (live.gone || live.run === undefined || runView === undefined) return null;
  const model = restingModel(live, login, () => undefined, [], !newest);
  return newest ? (
    <runView.RunView model={model} viewRef={viewRef} />
  ) : (
    <runView.TurnView model={model} turn={id} />
  );
}

function continueInPanel(conversation: GoingConversationRead, login: string): void {
  const turns = conversation.turns ?? [];
  const newest = turns.at(-1);
  if (newest === undefined) return;
  // The newest turn's place, never the first one's: null when it had none, or when Dispatch hides
  // it because the person can no longer read it.
  const context = conversation.latest_context;
  keepAtSide({
    draft: "",
    earlier: turns.slice(0, -1).map((turn) => turn.id),
    id: newest.id,
    login,
    place:
      context === null
        ? undefined
        : {
            context: {
              block: context.block,
              blocks: [],
              issue: context.issue,
              issues: [],
              path: context.path,
              project: context.project,
              selection: "",
              session: "",
            },
            scope: undefined,
          },
    typed: newest.words,
  });
}

function ConversationView({ id }: { readonly id: string }): ReactNode {
  const login = useQuery(whoAmIQuery()).data?.login;
  const read = useQuery(conversationQuery(id));
  const conversation = read.data;
  const turns = conversation?.turns ?? [];
  const gone = read.isError && read.error instanceof ApiError && read.error.status === 404;
  useEffect(() => {
    void loadRunView().catch(() => undefined);
    void preloadSidePanel().catch(() => undefined);
  }, []);
  return (
    <section aria-label="Conversation with the command bar" data-testid="command-bar-conversation">
      <header className={`mb-5 border-b pb-4 ${borderDefault}`}>
        <Link className={`text-sm ${linkText} ${linkHoverText}`} to={HISTORY_PATH}>
          {HISTORY_TITLE}
        </Link>
        <h1
          className={`mt-1 text-[22px] font-semibold tracking-tight ${textPrimaryOnCanvas}`}
          data-testid="conversation-title"
        >
          {conversation?.title ?? ""}
        </h1>
        {conversation === undefined ? null : (
          <p className={`mt-1 flex flex-wrap items-center gap-x-3 text-sm ${textMutedOnCanvas}`}>
            <StateChip state={conversationState(conversation)} />
            {conversationPlace(conversation.context) ?? null}
            <span>
              {conversation.turn_count} {conversation.turn_count === 1 ? "request" : "requests"}
            </span>
            <span>
              Dispatch forgets it <Timestamp at={conversation.kept_until} />
            </span>
          </p>
        )}
        {conversation === undefined || login === undefined || turns.length === 0 ? null : (
          <div className="mt-3">
            <Button onClick={() => continueInPanel(conversation, login)} variant="secondary">
              Continue in the panel
            </Button>
          </div>
        )}
      </header>
      {gone ? (
        <p className={dangerText}>{CONVERSATION_GONE}</p>
      ) : read.isPending ? (
        <LoadingSkeleton label="Loading this conversation" />
      ) : read.isError && conversation === undefined ? (
        <QueryError
          message={CONVERSATION_NOT_LOADED}
          onRetry={() => {
            void read.refetch();
          }}
          retrying={read.isFetching}
        />
      ) : (
        <div
          className={`flex min-w-0 flex-col gap-4 rounded-lg border p-3 ${card} ${borderDefault}`}
        >
          {turns.map((turn, at) => (
            <HistoryTurn
              id={turn.id}
              key={turn.id}
              login={login}
              newest={at === turns.length - 1}
            />
          ))}
        </div>
      )}
    </section>
  );
}

export function HistoryPage(): ReactNode {
  const { id } = useParams();
  useDocumentTitle(`${HISTORY_TITLE} · Dispatch`);
  return id === undefined ? <ConversationList /> : <ConversationView id={id} />;
}
