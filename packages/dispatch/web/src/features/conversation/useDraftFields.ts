import { type Dispatch, type RefObject, type SetStateAction, useCallback, useState } from "react";
import { appendInFocusedTextarea, appendToDraft, markHostEdit } from "../../lib/textarea-edit";
import { type FollowedBlocks, followEdit } from "./block-spans";
import {
  type AskOptionDraft,
  type Draft,
  emptyAskOption,
  openingSeeds,
  type SeededMention,
  seededDraft,
  seedHostedDraft,
} from "./composer-draft";
import type { ComposerOwner } from "./composer-model";
import type { MentionFieldChange, MentionFieldHandle } from "./MentionField";
import type { SentRequest } from "./send-request";
import type { DraftHost } from "./useComposerMoves";

interface DraftFieldsInput {
  readonly body: string;
  readonly field: RefObject<MentionFieldHandle | null>;
  readonly focusAddedOptionRef: RefObject<boolean>;
  readonly followedBlocksRef: RefObject<FollowedBlocks | undefined>;
  readonly host: DraftHost | undefined;
  readonly hostSeedsRef: RefObject<readonly SeededMention[]>;
  readonly owner: ComposerOwner;
  readonly previousBodyRef: RefObject<string>;
  readonly replaceDraft: (draft: Draft) => void;
  readonly replacement: string;
  readonly replacementField: RefObject<MentionFieldHandle | null>;
  readonly replySeedsRef: RefObject<readonly SeededMention[]>;
  readonly seedMentions: readonly { readonly target: string; readonly title: string }[];
  readonly setAskOptions: Dispatch<SetStateAction<AskOptionDraft[]>>;
  readonly setBody: (body: string) => void;
}

export function useDraftFields({
  body,
  field,
  focusAddedOptionRef,
  followedBlocksRef,
  host,
  hostSeedsRef,
  owner,
  previousBodyRef,
  replaceDraft,
  replacement,
  replacementField,
  replySeedsRef,
  seedMentions,
  setAskOptions,
  setBody,
}: DraftFieldsInput) {
  const [pickerOpen, setPickerOpen] = useState(false);
  const [ownQuestion, setOwnQuestion] = useState(false);
  const confirmingDiscard = host === undefined ? ownQuestion : host.asking === "box";
  const setConfirmingDiscard = host === undefined ? setOwnQuestion : host.onAsk;
  const dismissDiscardPrompt = () => setConfirmingDiscard(false);

  const onBodyChange = (change: MentionFieldChange) => {
    followedBlocksRef.current = followEdit(
      followedBlocksRef.current,
      change.body,
      change.range,
      change.inputType
    );
    previousBodyRef.current = change.body;
    if (replySeedsRef.current.length > 0) {
      replySeedsRef.current = openingSeeds(change.body, replySeedsRef.current);
    }
    if (hostSeedsRef.current.length > 0) {
      hostSeedsRef.current =
        change.range !== undefined &&
        change.range.start < (hostSeedsRef.current[0]?.text.length ?? 0)
          ? []
          : openingSeeds(change.body, hostSeedsRef.current);
    }
    setBody(change.body);
    dismissDiscardPrompt();
  };
  const addAskOption = () => {
    focusAddedOptionRef.current = true;
    setAskOptions((current) => [...current, emptyAskOption()]);
    dismissDiscardPrompt();
  };
  const updateAskOption = (index: number, field: "description" | "label", value: string) => {
    setAskOptions((current) =>
      current.map((option, currentIndex) =>
        currentIndex === index ? { ...option, [field]: value } : option
      )
    );
    dismissDiscardPrompt();
  };
  const clearDraft = () => {
    if (host !== undefined) {
      const seed = seedHostedDraft("", seedMentions[0]);
      hostSeedsRef.current = seed.seeds;
      replaceDraft({ body: seed.body });
    } else {
      replaceDraft({ body: seededDraft(seedMentions, "", owner) });
    }
    setAskOptions([emptyAskOption()]);
  };

  return {
    addAskOption,
    clearDraft,
    closePicker: () => field.current?.closePicker(),
    confirmingDiscard,
    dismissDiscardPrompt,
    onBodyChange,
    pickerOpen,
    readBody: () => field.current?.textarea()?.value ?? body,
    readReplacement: () => replacementField.current?.textarea()?.value ?? replacement,
    setConfirmingDiscard,
    setPickerOpen,
    updateAskOption,
  };
}

export function askOptionRows(ask: SentRequest["ask"] | undefined): AskOptionDraft[] {
  return ask === undefined || ask.options.length === 0
    ? [emptyAskOption()]
    : ask.options.map((option) => ({
        ...emptyAskOption(),
        description: option.description ?? "",
        label: option.label,
      }));
}

export function useAppendToField(
  field: RefObject<MentionFieldHandle | null>,
  setBody: Dispatch<SetStateAction<string>>,
  previousBodyRef: RefObject<string>
) {
  return useCallback(
    (texts: readonly string[]) => {
      for (const text of texts) {
        const current = previousBodyRef.current;
        const next = appendToDraft(current, text);
        const textarea = field.current?.textarea() ?? null;
        if (
          appendInFocusedTextarea(textarea, current, next, () => {
            previousBodyRef.current = next;
            setBody(next);
          })
        ) {
          continue;
        }
        markHostEdit(textarea, (body) => appendToDraft(body, text));
        setBody((body) => {
          const appended = appendToDraft(body, text);
          previousBodyRef.current = appended;
          return appended;
        });
      }
    },
    [field, previousBodyRef, setBody]
  );
}
