import {
  type Dispatch,
  type RefObject,
  type SetStateAction,
  useCallback,
  useRef,
  useState,
} from "react";

import type { AskUrgency } from "../../api/types";
import { appendToDraft } from "../artifacts/ArtifactUpload";
import { type FollowedBlocks, followEdit } from "./block-spans";
import {
  type AskOptionDraft,
  type Draft,
  emptyAskOption,
  openingSeeds,
  type SeededMention,
  seededDraft,
} from "./composer-draft";
import type { ComposerOwner } from "./composer-model";
import type { MentionFieldChange, MentionFieldHandle } from "./MentionField";
import type { SentRequest } from "./send-request";
import type { MountDraft } from "./useKeptDrafts";

interface DraftFieldsInput {
  readonly dismissDiscardPrompt: () => void;
  readonly field: RefObject<MentionFieldHandle | null>;
  readonly initial: MountDraft;
  readonly previousBodyRef: RefObject<string>;
  readonly replacementField: RefObject<MentionFieldHandle | null>;
  readonly replySeedsRef: RefObject<readonly SeededMention[]>;
}

export function useDraftFields({
  dismissDiscardPrompt,
  field,
  initial,
  previousBodyRef,
  replacementField,
  replySeedsRef,
}: DraftFieldsInput) {
  const [body, setBody] = useState(initial.body);
  const [replacement, setReplacement] = useState(initial.replacement);
  /** The edited comment's blocks as the field's edits moved them, while the blocks route has
   *  answered them; Save carries their ids (`carriedBlocks`). */
  const followedBlocks = useRef<FollowedBlocks | undefined>(undefined);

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
    followedBlocks.current = followEdit(
      followedBlocks.current,
      change.body,
      change.range,
      change.inputType
    );
    previousBodyRef.current = change.body;
    if (replySeedsRef.current.length > 0) {
      replySeedsRef.current = openingSeeds(change.body, replySeedsRef.current);
    }
    setBody(change.body);
    dismissDiscardPrompt();
  };
  const onReplacementChange = (value: string) => {
    setReplacement(value);
    dismissDiscardPrompt();
  };

  return {
    body,
    replacement,
    setBody,
    setReplacement,
    followedBlocks,
    onBodyChange,
    onReplacementChange,
    closePicker: () => field.current?.closePicker(),
    readBody: () => field.current?.textarea()?.value ?? body,
    readFollowedBlocks: () => followedBlocks.current,
    readReplacement: () => replacementField.current?.textarea()?.value ?? replacement,
    readReplySeeds: () => replySeedsRef.current,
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

// Separate from the body fields so the composer's replaceDraft callback stays between them.
export function useAskFields(
  initialAsk: MountDraft["ask"],
  focusAddedOptionRef: RefObject<boolean>,
  dismissDiscardPrompt: () => void
) {
  const [askOptions, setAskOptions] = useState<AskOptionDraft[]>(() => askOptionRows(initialAsk));
  const [multiple, setMultiple] = useState(initialAsk?.multiple ?? false);
  const [urgency, setUrgency] = useState<AskUrgency>(initialAsk?.urgency ?? "med");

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
  const removeAskOption = (index: number) => {
    setAskOptions((current) => current.filter((_option, currentIndex) => currentIndex !== index));
  };

  return {
    askOptions,
    multiple,
    urgency,
    setAskOptions,
    setMultiple,
    setUrgency,
    addAskOption,
    updateAskOption,
    removeAskOption,
  };
}

/** Adds `texts` to the end of the field - the references of files that landed into the draft it
 *  shows (`useDraftHomes`) - where the reader did not type them, so their next edit is measured
 *  from here (`previousBody`). A pick is the field's own edit, which `onBodyChange` measures. */
export function useAppendToField(
  setBody: Dispatch<SetStateAction<string>>,
  previousBodyRef: RefObject<string>
) {
  return useCallback(
    (texts: readonly string[]) => {
      setBody((current) => {
        const next = texts.reduce((text, added) => appendToDraft(text, added), current);
        previousBodyRef.current = next;
        return next;
      });
    },
    [previousBodyRef, setBody]
  );
}

/** The whole draft, gone - the body, a suggestion's replacement and an ask's options - on a
 *  successful send and on Discard alike, in every host, leaving what a fresh
 *  mount shows: a host whose `onClose` only moves focus (`AgentsPage`'s rows) keeps the composer
 *  mounted, and it must read as a new one would. That includes the channel's own mentions: an
 *  issue comment an Agents row writes reaches its agent only by mentioning it, so every message
 *  after the first is seeded as the first was. The kind, the urgency and `Allow multiple` are
 *  the reader's settings, not the draft, and stay. */
export function makeClearDraft(
  replaceDraft: (draft: Draft) => void,
  setAskOptions: (options: AskOptionDraft[]) => void,
  seedMentions: readonly { readonly target: string; readonly title: string }[],
  owner: ComposerOwner
): () => void {
  return () => {
    replaceDraft({ body: seededDraft(seedMentions, "", owner) });
    setAskOptions([emptyAskOption()]);
  };
}
