import { type ReactNode, useId, useRef, useState } from "react";

import type { IssueDetails, Message } from "../../../api/types";
import { Chip } from "../../../components/Chip";
import { dsCardFrame, dsCardHead } from "../../../theme/classes";
import { pageInkText, pageMutedText } from "../../../theme/shell-classes";
import {
  type AgentChoiceWords,
  AgentRecipientList,
  type ChosenAgent,
} from "../../agents/AgentRecipientList";
import { plainDelivery } from "../../conversation/delivery";
import { useAgents } from "../../conversation/useAgents";
import { pageChrome } from "../../issue/text-marks";
import { ANSWER_LINES, EMPTY_STATE_LINES, THREADS_ANSWERS, THREADS_WORDS } from "../page-words";
import { PostBox } from "./CommentBox";
import { MessageBox } from "./MessageBox";
import { listedRecipient, MessageRecipient } from "./message-recipient";

/** What New thread sent, which the view opens: the message Dispatch answered, or the id of the
 *  post's comment. */
export type NewThreadSent =
  | { readonly kind: "message"; readonly message: Message }
  | { readonly kind: "post"; readonly id: string };

/** What New thread writes (content NEW-3): a message to the chosen agent, or a post on the
 *  issue. */
type Writes = "message" | "post";

/** The chooser's words, in Threads' words file (content NEW-4 to NEW-15). */
const CHOOSER_WORDS: AgentChoiceWords = {
  choose: THREADS_WORDS.choose_agent,
  failed: `${ANSWER_LINES.threads_agents_unreadable} ${ANSWER_LINES.threads_agents_retry}`,
  label: THREADS_WORDS.chooser,
  loading: THREADS_WORDS.loading_agents,
  none: EMPTY_STATE_LINES.threads_no_agents,
  noMatch: (words) => `${THREADS_ANSWERS.no_agent.before}${words}${THREADS_ANSWERS.no_agent.after}`,
  search: THREADS_WORDS.chooser_filter,
  states: {
    "not-running": THREADS_WORDS.agent_states["not-running"],
    running: THREADS_WORDS.agent_states.running,
    unresponsive: THREADS_WORDS.agent_states.unresponsive,
  },
};

/**
 * New thread (dispatch://INFRA-6935, spec R4 and content section 11;
 * dispatch://INFRA-5704/spec#b-r-new-thread, R10), in the record's column, in the card's frame
 * under its head band "New thread", as a record's frame is drawn. Its groups, in their order:
 *
 * 1. The two-way choice of what it writes (content NEW-3): "Message to the agent", on as it opens,
 *    or "Post on the issue", the page's ghost switch (`Chip`'s `ghost-control` shape). In post mode a line
 *    under it says where the words go: "On the issue", or "On the issue, naming" and the chosen
 *    agent.
 * 2. The chooser of the agent, labelled "Agent" ("Agent (optional)" in post mode, where a post may
 *    name no agent): the single choice of the one list of agents a page writes to
 *    (`AgentRecipientList`'s `choice`, spec R4), a trigger reading "Choose an agent" whose list
 *    stands open as New thread opens, with the caret in its filter, the shared `SearchBox`
 *    (NEW-5). A press on an option, or Enter on the option the arrows mark, chooses that agent,
 *    shuts the list, names the agent on the trigger and puts the caret in the box (NEW-11); one
 *    Tab from the filter reaches the box too.
 * 3. The box: in message mode this part's own `MessageBox` ("Message", `threads-new-thread` in
 *    `DISPATCH_WRITING_BOXES`), whose "To ‹agent›" says where the message goes, so `@` offers
 *    nothing (R11); in post mode the comment box `PostBox` ("Post"), with its `@` (BOX-6). Each
 *    keeps its own draft under its own send name.
 *
 * Send in message mode writes a root message of the issue with the chosen agent's address, in the
 * mode `plainDelivery` gives the capabilities of the live session that receives it, or `aside` for
 * a role no live session holds, as `features/search/new-issue.ts` sends one; it waits for an agent
 * and words. Where the receiving session advertises no delivery mode, the box says before the send
 * that a send to it records a failed attempt (`MessageBox`). Send in post mode writes a comment on
 * the issue that names the chosen agent, if any, and waits for words alone (NEW-17, NEW-18).
 * `onSent` takes what was sent, which the view opens the new thread from.
 */
export function NewThread({
  issue,
  onSent,
}: {
  readonly issue: IssueDetails;
  readonly onSent: (sent: NewThreadSent) => void;
}): ReactNode {
  const [writes, setWrites] = useState<Writes>("message");
  const headId = useId();
  const [chosen, setChosen] = useState<ChosenAgent>();
  const [displayName, setDisplayName] = useState<string>();
  // The registry the chooser reads, from the cache: who receives the chosen address now.
  const { agents } = useAgents(false);
  const box = useRef<HTMLDivElement>(null);
  const post = writes === "post";
  const receiver = chosen === undefined ? undefined : listedRecipient(agents, chosen.target);
  // The chooser owns the live/last-listed display label. The pick's original name stays separate
  // because it is still the name written into a post's mention.
  const recipientNames = chosen === undefined ? undefined : { chosen: displayName ?? chosen.name };

  return (
    <section
      aria-labelledby={headId}
      className={`min-w-0 w-full rounded-lg border ${dsCardFrame}`}
      data-new-thread=""
    >
      {/* The card's frame and its head band, as a record's frame is drawn, the head its words
          alone (the layouts' `new-open` and `new-chosen`). */}
      <header
        className={`flex min-h-11 min-w-0 items-center rounded-t-lg px-4 py-2 max-md:px-3 ${dsCardHead}`}
      >
        <h2 className={`text-sm font-semibold ${pageInkText}`} id={headId} {...pageChrome}>
          {THREADS_WORDS.new_thread}
        </h2>
      </header>
      <div className="flex min-w-0 flex-col gap-3 px-4 pt-3 pb-4 max-md:px-3">
        <fieldset
          aria-label={THREADS_WORDS.writes}
          className="m-0 flex flex-wrap gap-1 border-0 p-0"
        >
          <Chip onClick={() => setWrites("message")} pageShape="ghost-control" selected={!post}>
            {THREADS_WORDS.write_message}
          </Chip>
          <Chip onClick={() => setWrites("post")} pageShape="ghost-control" selected={post}>
            {THREADS_WORDS.write_post}
          </Chip>
        </fieldset>
        {post ? (
          <p className={`text-sm ${pageMutedText}`}>
            {chosen === undefined ? (
              <span {...pageChrome}>{THREADS_WORDS.on_issue}</span>
            ) : (
              <>
                <span {...pageChrome}>{THREADS_WORDS.on_issue_naming} </span>
                <MessageRecipient names={recipientNames} target={chosen.target} />
              </>
            )}
          </p>
        ) : null}
        <AgentRecipientList
          choice={{
            chosen,
            opened: true,
            issue,
            label: post ? THREADS_WORDS.chooser_optional : undefined,
            onChoose: (next) => {
              setChosen(next);
              setDisplayName(next.name);
              box.current?.querySelector("textarea")?.focus();
            },
            onDisplayNameChange: setDisplayName,
            words: CHOOSER_WORDS,
          }}
        />
        <div data-thread-box="new" ref={box}>
          {post ? (
            <PostBox
              issueKey={issue.key}
              mention={
                chosen === undefined ? undefined : { target: chosen.target, title: chosen.name }
              }
              onSent={(id) => onSent({ id, kind: "post" })}
              sendKey={["threads-new-post", issue.key]}
            />
          ) : (
            <MessageBox
              address={
                chosen === undefined
                  ? undefined
                  : {
                      thread: {
                        delivery:
                          receiver === undefined
                            ? "aside"
                            : plainDelivery([receiver.capabilities ?? []]),
                        target: chosen.target,
                      },
                    }
              }
              issueKey={issue.key}
              label={THREADS_WORDS.message_box}
              onSent={(message) => onSent({ kind: "message", message })}
              recipientNames={recipientNames}
              sendKey={["threads-new-thread", issue.key]}
            />
          )}
        </div>
      </div>
    </section>
  );
}
