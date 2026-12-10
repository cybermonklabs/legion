import { type Dispatch, type RefObject, type SetStateAction, useCallback, useState } from "react";

import { appendToDraft } from "../artifacts/ArtifactUpload";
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
import { appendInFocusedTextarea, markHostEdit } from "./textarea-edit";

interface DraftFieldsInput {
  readonly body: string;
  readonly field: RefObject<MentionFieldHandle | null>;
  readonly focusAddedOptionRef: RefObject<boolean>;
  readonly followedBlocksRef: RefObject<FollowedBlocks | undefined>;
  /** The mentions a host that keeps the draft itself seeded at the front of the field
   *  (`hostDraft`), which the reader's own edit across them lets go. */
  readonly hostSeedsRef: RefObject<readonly SeededMention[]>;
  /** Whether the host keeps the draft itself (`hostDraft`). */
  readonly hosted: boolean;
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

/** The draft's fields as the reader edits them - the body, the ask's options - with the picker
 *  and the discard prompt that an edit of either closes, and the moves that reset or read them. */
export function useDraftFields({
  body,
  field,
  focusAddedOptionRef,
  followedBlocksRef,
  hostSeedsRef,
  hosted,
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
  /** Whether the field's reference picker is showing, which the docked composer rises over the
   *  page for. The field tells it (`onPickerOpenChange`); the list itself is the field's. */
  const [pickerOpen, setPickerOpen] = useState(false);
  const [confirmingDiscard, setConfirmingDiscard] = useState(false);
  const dismissDiscardPrompt = () => setConfirmingDiscard(false);

  /** One edit of the body field: the text, and the edit the browser named, which moves the
   *  edited comment's blocks with it. `mapSpans` takes that range only where it explains the
   *  edit of the value the spans follow, which is the textarea's own (LF for an edited body's
   *  CR LF). It keeps of the issue page's line's mentions those that still open the draft
   *  (`openingSeeds`): one the reader's edit took out, changed or put words in front of is the
   *  line's no more, so a link the reader writes in its place - at the front, exactly as the line
   *  wrote it, included - is theirs, and the line's end of the reply leaves it. It is read at the
   *  reader's edit and never from an effect over the body, which would read a draft put in the
   *  field (`replaceDraft`) before the mentions set with it. */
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
      // Even replacing the seed with identical text is a reader's edit when it crosses the link.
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
  /** The whole draft, gone - the body, a suggestion's replacement and an ask's options - on a
   *  successful send and on Discard alike, in every host, leaving what a fresh
   *  mount shows: a host whose `onClose` only moves focus (`AgentsPage`'s rows) keeps the composer
   *  mounted, and it must read as a new one would. That includes the channel's own mentions: an
   *  issue comment an Agents row writes reaches its agent only by mentioning it, so every message
   *  after the first is seeded as the first was. The kind, the urgency and `Allow multiple` are
   *  the reader's settings, not the draft, and stay. */
  const clearDraft = () => {
    if (hosted) {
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

/** The option rows an ask's fields show for `ask`, as a draft keeps it: its options, or one empty
 *  row where it has none. */
export function askOptionRows(ask: SentRequest["ask"] | undefined): AskOptionDraft[] {
  return ask === undefined || ask.options.length === 0
    ? [emptyAskOption()]
    : ask.options.map((option) => ({
        ...emptyAskOption(),
        description: option.description ?? "",
        label: option.label,
      }));
}

/** Adds `texts` to the end of the field - the references of files that landed into the draft it
 *  shows (`useDraftHomes`) - where the reader did not type them, so their next edit is measured
 *  from here (`previousBody`). Each is one step of the box's undo: a native edit where the box
 *  takes one, else the body's write, noted as an edit of the box's own (`markHostEdit`). A pick is
 *  the field's own edit, which `onBodyChange` measures. */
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
