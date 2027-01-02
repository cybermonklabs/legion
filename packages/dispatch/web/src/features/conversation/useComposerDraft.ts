import type { AskUrgency } from "@legion/contracts";
import {
  useCallback,
  useEffect,
  useEffectEvent,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { resetTextareaHistory } from "../../hooks/textarea-history";
import { appendInFocusedTextarea, appendToDraft, markHostEdit } from "../../lib/textarea-edit";
import {
  type DraftPartyReader,
  loadedDraftPartyReader,
  useDraftPartyReader,
} from "../refs/draft-party-reader";
import { partyReferenceCandidates } from "../refs/party-references";
import { useFieldTextarea, useQuotePlacement } from "../threads/quote-reply";
import { type FollowedBlocks, followEdit } from "./block-spans";
import {
  type AskOptionDraft,
  type Draft,
  emptyAskOption,
  freshHostedDraft,
  freshSeededDraft,
  openingSeeds,
  prefillMentions,
  replyPrefill,
  type SeededMention,
  seededDraft,
  seedHostedDraft,
  withoutOpeningSeeds,
} from "./composer-draft";
import type { ComposerAnchor, ComposerKind, ComposerOwner, ReplyTarget } from "./composer-model";
import type { HeldSend } from "./held-sends";
import type { HostDraft } from "./hosted-draft";
import type { MentionFieldChange, MentionFieldHandle } from "./MentionField";
import { heldSeeds, type SentDraft, type SentRequest } from "./send-request";
import type { UnsentDrafts } from "./unsent-drafts";
import { type MountDraft, mountDraft } from "./useKeptDrafts";

interface ComposerDraftInput {
  readonly anchor: ComposerAnchor | undefined;
  readonly edit: { readonly body: string; readonly id: string } | undefined;
  readonly held: HeldSend | undefined;
  readonly hostDraft: HostDraft | undefined;
  readonly inline: boolean;
  readonly keptName: string | undefined;
  readonly kind: ComposerKind;
  readonly owner: ComposerOwner;
  readonly replyTo: ReplyTarget | null;
  readonly seedMentions: readonly { readonly target: string; readonly title: string }[];
  readonly standing: boolean;
  readonly unsent: UnsentDrafts;
}

type OpenedDraft = MountDraft & {
  readonly seeds: readonly SeededMention[];
  readonly seedPending?: true;
};

function openDraft({ hostDraft, keptName, ...shown }: ComposerDraftInput): OpenedDraft {
  const mounted = mountDraft({ ...shown, composerName: keptName });
  if (hostDraft === undefined) return { ...mounted, seeds: [] };
  const seeded = seedHostedDraft(
    hostDraft.starting,
    shown.seedMentions[0],
    loadedDraftPartyReader()
  );
  return {
    ...mounted,
    ...(seeded ?? { body: hostDraft.starting, seedPending: true, seeds: [] }),
    ask: undefined,
    replacement: "",
    taken: false,
  };
}

function askOptionRows(ask: SentRequest["ask"] | undefined): AskOptionDraft[] {
  return ask === undefined || ask.options.length === 0
    ? [emptyAskOption()]
    : ask.options.map((option) => ({
        ...emptyAskOption(),
        description: option.description ?? "",
        label: option.label,
      }));
}

export function useComposerDraft(input: ComposerDraftInput) {
  const { held, hostDraft, owner, seedMentions } = input;
  const seedKey = [owner.kind, ...seedMentions.map((mention) => mention.target)].join("\n");
  const [initial] = useState(() => openDraft(input));
  const field = useRef<MentionFieldHandle | null>(null);
  const replacementField = useRef<MentionFieldHandle | null>(null);
  const optionLabelFields = useRef<Array<MentionFieldHandle | null>>([]);
  const focusAddedOption = useRef(false);
  const previousBody = useRef(initial.body);
  const replySeeds = useRef<readonly SeededMention[]>(heldSeeds(held?.request));
  const hostSeeds = useRef<readonly SeededMention[]>(initial.seeds);
  const seededFor = useRef(initial.seedPending ? undefined : seedKey);
  const followedBlocks = useRef<FollowedBlocks | undefined>(undefined);
  const [body, setBody] = useState(initial.body);
  const [replacement, setReplacement] = useState(initial.replacement);
  const [askOptions, setAskOptions] = useState<AskOptionDraft[]>(() => askOptionRows(initial.ask));
  const [multiple, setMultiple] = useState(initial.ask?.multiple === true);
  const [urgency, setUrgency] = useState<AskUrgency>(initial.ask?.urgency ?? "med");
  const [pickerOpen, setPickerOpen] = useState(false);
  const [ownQuestion, setOwnQuestion] = useState(false);

  const candidates = useMemo(() => partyReferenceCandidates(body), [body]);
  const reader = useDraftPartyReader(
    candidates.length > 0 || hostDraft?.prepareComment !== undefined
  );
  const reportBody = useRef(hostDraft?.onChange);
  reportBody.current = hostDraft?.onChange;
  useEffect(() => reportBody.current?.(withoutOpeningSeeds(body, hostSeeds.current)), [body]);

  const writeDraft = useCallback((draft: Draft) => {
    resetTextareaHistory(field.current?.textarea() ?? null, draft.body);
    resetTextareaHistory(replacementField.current?.textarea() ?? null, draft.replacement ?? "");
    setBody(draft.body);
    previousBody.current = draft.body;
    followedBlocks.current = followEdit(followedBlocks.current, draft.body, undefined, undefined);
    setReplacement(draft.replacement ?? "");
  }, []);
  const replaceDraft = useCallback(
    (draft: Draft) => {
      seededFor.current = seedKey;
      writeDraft(draft);
    },
    [seedKey, writeDraft]
  );
  const placeQuote = useQuotePlacement(useFieldTextarea(field), body);
  const insertQuote = useCallback(
    (blocks: readonly string[]) =>
      placeQuote(blocks, (quoted) => {
        previousBody.current = quoted;
        followedBlocks.current = followEdit(followedBlocks.current, quoted, undefined, undefined);
        setBody(quoted);
      }),
    [placeQuote]
  );
  const appendToField = useCallback((texts: readonly string[]) => {
    for (const text of texts) {
      const current = previousBody.current;
      const next = appendToDraft(current, text);
      const textarea = field.current?.textarea() ?? null;
      if (
        appendInFocusedTextarea(textarea, current, next, () => {
          previousBody.current = next;
          setBody(next);
        })
      ) {
        continue;
      }
      markHostEdit(textarea, (body) => appendToDraft(body, text));
      setBody((body) => {
        const appended = appendToDraft(body, text);
        previousBody.current = appended;
        return appended;
      });
    }
  }, []);
  const replaceAsk = useCallback((ask: SentRequest["ask"]) => {
    setAskOptions(askOptionRows(ask));
    setMultiple(ask.multiple);
    setUrgency(ask.urgency);
  }, []);

  const confirmingDiscard = hostDraft === undefined ? ownQuestion : hostDraft.asking === "box";
  const setConfirmingDiscard = hostDraft === undefined ? setOwnQuestion : hostDraft.onAsk;
  const dismissDiscardPrompt = () => setConfirmingDiscard(false);

  const onBodyChange = (change: MentionFieldChange) => {
    followedBlocks.current = followEdit(
      followedBlocks.current,
      change.body,
      change.range,
      change.inputType
    );
    previousBody.current = change.body;
    if (replySeeds.current.length > 0) {
      replySeeds.current = openingSeeds(change.body, replySeeds.current);
    }
    if (hostSeeds.current.length > 0) {
      hostSeeds.current =
        change.range !== undefined && change.range.start < (hostSeeds.current[0]?.text.length ?? 0)
          ? []
          : openingSeeds(change.body, hostSeeds.current);
    }
    setBody(change.body);
    dismissDiscardPrompt();
  };
  const addAskOption = () => {
    focusAddedOption.current = true;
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
    if (hostDraft !== undefined) {
      const seed = freshHostedDraft(seedMentions[0]);
      hostSeeds.current = seed.seeds;
      replaceDraft({ body: seed.body });
    } else {
      replaceDraft({ body: freshSeededDraft(seedMentions) });
    }
    setAskOptions([emptyAskOption()]);
  };

  const prefillReply = useCallback(
    (reply: ReplyTarget, keepsSeeds: boolean): string => {
      const prefill = replyPrefill(reply);
      if (keepsSeeds) replySeeds.current = prefillMentions(reply);
      replaceDraft(prefill);
      return prefill.body;
    },
    [replaceDraft]
  );

  const seedPending = () => seededFor.current !== seedKey;
  const reseed = (
    draft: string,
    withReader: DraftPartyReader | undefined,
    seeds: readonly SeededMention[]
  ) => {
    if (hostDraft !== undefined) {
      return seedHostedDraft(withoutOpeningSeeds(draft, seeds), seedMentions[0], withReader);
    }
    const seeded = seededDraft(seedMentions, draft, owner, withReader);
    return seeded === undefined ? undefined : { body: seeded, seeds };
  };
  const takeSeededDraft = (draft: SentDraft) => {
    const seeded = reseed(draft.body, reader, hostSeeds.current);
    seededFor.current = seeded === undefined ? undefined : seedKey;
    writeDraft({ ...draft, body: seeded?.body ?? draft.body });
  };
  const takeSeed = useEffectEvent(() => {
    if (!seedPending()) return;
    const written = previousBody.current;
    const seeded = reseed(written, reader, hostSeeds.current);
    if (seeded === undefined) return;
    seededFor.current = seedKey;
    hostSeeds.current = seeded.seeds;
    if (seeded.body !== written) writeDraft({ body: seeded.body, replacement });
  });
  useLayoutEffect(() => {
    takeSeed();
  });

  return {
    addAskOption,
    appendToField,
    askOptions,
    body,
    candidates,
    clearDraft,
    closePicker: () => field.current?.closePicker(),
    confirmingDiscard,
    dismissDiscardPrompt,
    field,
    focusAddedOption,
    followedBlocks,
    hostSeeds,
    initial,
    insertQuote,
    multiple,
    onBodyChange,
    optionLabelFields,
    pickerOpen,
    prefillReply,
    previousBody,
    readBody: () => field.current?.textarea()?.value ?? body,
    reader,
    readReplacement: () => replacementField.current?.textarea()?.value ?? replacement,
    replaceAsk,
    replaceDraft,
    replacement,
    replacementField,
    replySeeds,
    reseed,
    seedPending,
    setAskOptions,
    setConfirmingDiscard,
    setMultiple,
    setPickerOpen,
    setReplacement,
    setUrgency,
    takeSeededDraft,
    updateAskOption,
    urgency,
  };
}
