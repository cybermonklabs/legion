import { Button } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useId, useMemo, useState } from "react";
import { usePageRead } from "../../api/page-error";
import { handoffQuery } from "../../api/queries";
import { LoadingLine } from "../../components/LoadingLine";
import { Timestamp } from "../../components/list/age";
import { ScrollingText } from "../../components/ScrollingText";
import { HANDOFF_DATA_TEXT_LABEL } from "../../components/scroller-labels";
import { useTurnFirstScreen } from "../../components/turn-first-screen";
import { textPrimaryOnSurface } from "../../theme/classes";
import {
  dangerText,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { AgentName } from "../refs/AgentName";
import { MarkdownBody } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";
import type { DwellRef } from "../shell/useDwell";
import {
  AvatarTurn,
  AvatarTurnLine,
  AvatarTurnText,
  TurnPin,
  UnreadMark,
} from "./ConversationCards";
import { type Conversation, handoffFields } from "./conversation-model";
import { TurnActions } from "./ReplyTurn";

const handoffPre = `mt-1 max-h-64 overflow-auto rounded-md p-2 text-xs whitespace-pre-wrap ${surfaceMutedBg} ${textMutedOnSurfaceMuted}`;

export function HandoffFields({ handoffId, id }: { handoffId: string; id: string }): ReactNode {
  const query = handoffQuery(handoffId);
  const handoff = useQuery(query);
  const { replaced } = usePageRead(query.queryKey, handoff);
  const fields = useMemo(
    () => (handoff.data === undefined ? undefined : handoffFields(handoff.data.body)),
    [handoff.data]
  );
  if (handoff.isPending) {
    return (
      <LoadingLine className="mt-2 text-sm" id={id}>
        Loading handoff…
      </LoadingLine>
    );
  }
  if (replaced || handoff.data === undefined) {
    return (
      <p className={`mt-2 text-sm ${dangerText}`} id={id}>
        Could not load the handoff.
      </p>
    );
  }
  const trees = handoff.data.field_trees;
  if (fields === undefined) {
    return (
      <div className="mt-2 text-sm" data-handoff-raw id={id}>
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={handoff.data.body}
          surface="conversation-handoff-body"
          tree={trees !== undefined && Object.hasOwn(trees, "") ? trees[""] : undefined}
          wholeText
        />
      </div>
    );
  }
  return (
    <dl className={`mt-2 flex flex-col gap-2 text-sm ${textPrimaryOnSurface}`} id={id}>
      {fields.map(({ field, label, path, shape, text }) => (
        <div data-handoff-field={field} key={`${field}/${label}`}>
          <dt className={`font-medium ${textMutedOnSurface}`}>{label}</dt>
          <dd className="min-w-0">
            {shape === "prose" ? (
              <MarkdownBody
                taskComments={WHOLE_TEXT}
                markdown={text}
                surface="conversation-handoff-body"
                tree={trees !== undefined && Object.hasOwn(trees, path) ? trees[path] : undefined}
                wholeText
              />
            ) : shape === "json" ? (
              <ScrollingText className={handoffPre} name={HANDOFF_DATA_TEXT_LABEL}>
                {text}
              </ScrollingText>
            ) : (
              <span className="break-words whitespace-pre-wrap">
                {}
                {text}
              </span>
            )}
          </dd>
        </div>
      ))}
    </dl>
  );
}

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
  useEffect(() => {
    if (current) setExpanded(true);
  }, [current]);
  const fieldsId = useId();
  const { author, phase, version } = item.handoff;
  const firstScreen = useTurnFirstScreen();
  return (
    <AvatarTurn current={current} id={item.id} register={register}>
      <AvatarTurnLine author={author}>
        <AvatarTurnText>
          <p className={`flex items-baseline gap-2 text-sm ${textSecondaryOnSurface}`}>
            <AgentName actor={author} className="font-semibold" inline />
            {}
            <span {...firstScreen}>
              <Timestamp at={item.handoff.created_at} />
            </span>
            <UnreadMark at={item.at} />
          </p>
          <p className={`font-medium ${textPrimaryOnSurface}`}>
            {phase} handoff, version {version}
          </p>
          <div className="flex min-h-8 any-pointer-coarse:min-h-11">
            <Button
              aria-controls={expanded ? fieldsId : undefined}
              aria-expanded={expanded}
              onClick={() => setExpanded((open) => !open)}
              variant="link"
              wrap
            >
              {expanded ? "Hide fields" : "Show fields"}
            </Button>
          </div>
          {expanded ? <HandoffFields handoffId={item.handoff.id} id={fieldsId} /> : null}
        </AvatarTurnText>
        <TurnActions>
          <TurnPin onPin={onPin} pinned={pinned} />
        </TurnActions>
      </AvatarTurnLine>
    </AvatarTurn>
  );
}
