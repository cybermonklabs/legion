import { Button, CardHeader } from "@legion/design";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useId, useMemo, useState } from "react";
import { api } from "../../api/client";
import { ScrollingText } from "../../components/ScrollingText";
import { HANDOFF_DATA_TEXT_LABEL } from "../../components/scroller-labels";
import { useAgentPerson } from "../refs/AgentName";
import { MarkdownBody } from "../refs/MarkdownBody";
import { relativeTimeLabel } from "../refs/relative-time";
import { useRelativeTimeTick } from "../refs/Timestamp";
import type { DwellRef } from "../shell/useDwell";
import { AvatarTurn } from "./ConversationCards";
import { type Conversation, handoffFields } from "./conversation-model";
import { useUnread } from "./tab-values";

const handoffPre =
  "mt-1 max-h-64 overflow-auto rounded-control bg-surface-hover p-2 type-meta text-text-muted whitespace-pre-wrap";

/** A handoff's body, fetched when the reader expands its card: each top-level field a labelled
 *  row, the `proof` list one row per entry. A version never changes once written, so the read
 *  is kept for the page's life. The words a session wrote - a field's string, a proof entry, or
 *  a body that is not a JSON object - are drawn by the renderer from the reading the server
 *  sends for each (`field_trees`, keyed by the text's JSON Pointer into the body, `""` for the
 *  whole of it), so a reference in them reads as its target's name and the page parses none of
 *  them. A tree is looked up among the answer's own keys alone, so no key reads a member every
 *  object inherits. A field of JSON is the session's data and is shown as the JSON it is (the
 *  reading list's `conversation-handoff-data`). */
function HandoffFields({ handoffId, id }: { handoffId: string; id: string }): ReactNode {
  const handoff = useQuery({
    queryKey: ["handoff", handoffId],
    queryFn: () => api.getHandoff(handoffId),
    staleTime: Number.POSITIVE_INFINITY,
  });
  const fields = useMemo(
    () => (handoff.data === undefined ? undefined : handoffFields(handoff.data.body)),
    [handoff.data]
  );
  if (handoff.isPending) {
    return (
      <p className="mt-2 type-body text-text-muted" id={id}>
        Loading handoff…
      </p>
    );
  }
  if (handoff.isError) {
    return (
      <p className="mt-2 type-body text-danger" id={id}>
        Could not load the handoff.
      </p>
    );
  }
  const trees = handoff.data.field_trees;
  if (fields === undefined) {
    return (
      <div className="mt-2 type-body" data-handoff-raw id={id}>
        <MarkdownBody
          markdown={handoff.data.body}
          surface="conversation-handoff-body"
          tree={trees !== undefined && Object.hasOwn(trees, "") ? trees[""] : undefined}
        />
      </div>
    );
  }
  return (
    <dl className="mt-2 flex flex-col gap-2 type-body text-text" id={id}>
      {fields.map(({ field, label, path, shape, text }) => (
        <div data-handoff-field={field} key={`${field}/${label}`}>
          <dt className="type-meta text-text-muted">{label}</dt>
          <dd className="min-w-0">
            {shape === "prose" ? (
              <MarkdownBody
                markdown={text}
                surface="conversation-handoff-body"
                tree={trees !== undefined && Object.hasOwn(trees, path) ? trees[path] : undefined}
              />
            ) : shape === "json" ? (
              // The session's data, as the JSON it is: the reading list's
              // `conversation-handoff-data`.
              <ScrollingText className={handoffPre} name={HANDOFF_DATA_TEXT_LABEL}>
                {text}
              </ScrollingText>
            ) : (
              <span className="break-words whitespace-pre-wrap">
                {/* A number, a boolean or null, as its JSON text: the reading list's
                    `conversation-handoff-data`. */}
                {text}
              </span>
            )}
          </dd>
        </div>
      ))}
    </dl>
  );
}

/** One version of a phase handoff: which phase and version, the session that wrote it and when.
 *  Nobody replies to a handoff, so the card's only control besides its pin is the disclosure
 *  that reads its body. */
export function HandoffTurn({
  current,
  item,
  onPin,
  pinned,
  register,
}: {
  current: boolean;
  item: Extract<Conversation, { kind: "handoff" }>;
  onPin: () => void;
  pinned: boolean;
  register?: DwellRef;
}): ReactNode {
  const [expanded, setExpanded] = useState(false);
  // The card a handoff's page address names opens its fields for the reader who followed it.
  useEffect(() => {
    if (current) setExpanded(true);
  }, [current]);
  const fieldsId = useId();
  const { author, phase, version } = item.handoff;
  const person = useAgentPerson(author);
  const unread = useUnread(item.at);
  useRelativeTimeTick();
  const createdAt = new Date(item.handoff.created_at);
  return (
    <AvatarTurn
      actions={{ pin: { onPin, pinned } }}
      author={author}
      current={current}
      id={item.id}
      register={register}
    >
      <CardHeader
        issue={{ kind: "item", title: `${phase} handoff, version ${version}` }}
        who={{ author: person, avatar: false }}
        time={{
          relative: relativeTimeLabel(createdAt, Date.now()) ?? item.handoff.created_at,
          full: createdAt.toLocaleString(),
          dateTime: item.handoff.created_at,
        }}
        status={{ record: unread ? { word: "New", tone: "progress" } : undefined }}
      />
      <Button
        aria-controls={expanded ? fieldsId : undefined}
        aria-expanded={expanded}
        variant="ghost"
        onClick={() => setExpanded((open) => !open)}
        type="button"
      >
        {expanded ? "Hide fields" : "Show fields"}
      </Button>
      {expanded ? <HandoffFields handoffId={item.handoff.id} id={fieldsId} /> : null}
    </AvatarTurn>
  );
}
