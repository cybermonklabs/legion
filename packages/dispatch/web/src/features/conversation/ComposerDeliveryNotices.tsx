import type { MessageDeliveryMode } from "@legion/contracts";
import type { ReactNode } from "react";
import { oneOrMany } from "./composer-delivery";
import { COMPOSER_WORDS, type ComposerWords } from "./composer-words";
import { MODE_LABELS, noDeliveryReasons, TITLES_JOINER } from "./delivery";
import { DELIVERY_COMMANDS } from "./send-words";

type NamedSession = { readonly title: string };
type DeliverySession = NamedSession & { readonly capabilities: readonly string[] };
type AlternativeMode = keyof ComposerWords["delivery"]["unsupported"]["instead"]["article"];

function titlesOf(named: readonly NamedSession[]): string {
  return named.map((option) => option.title).join(TITLES_JOINER);
}

function alternativeDeliveryText(
  alternatives: readonly AlternativeMode[],
  instead: ComposerWords["delivery"]["unsupported"]["instead"]
): string | null {
  if (alternatives.length === 0) return null;
  const commands = alternatives.map((mode) => DELIVERY_COMMANDS[mode]).join(instead.or);
  const labels = alternatives.map((mode) => `${instead.article[mode]}${MODE_LABELS[mode]}`);
  return `${instead.before}${commands}${instead.between}${labels.join(instead.or)}${instead.after}`;
}

export function ComposerDeliveryNotices({
  alternatives,
  deaf,
  deafOutlineMessage,
  failedTone,
  hasOutlineAnswers,
  inThread,
  mutedTone,
  outboundMode,
  plainMode,
  plainNotice,
  unsupported,
  unsupportedOptions,
  words: { plain: plainWords, unsupported: unsupportedWords },
}: {
  readonly alternatives: readonly AlternativeMode[];
  readonly deaf: boolean;
  readonly deafOutlineMessage: string | undefined;
  readonly failedTone: string;
  readonly hasOutlineAnswers: boolean;
  readonly inThread: boolean;
  readonly mutedTone: string;
  readonly outboundMode: MessageDeliveryMode | undefined;
  readonly plainMode: MessageDeliveryMode;
  readonly plainNotice: readonly NamedSession[];
  readonly unsupported: boolean;
  readonly unsupportedOptions: readonly DeliverySession[];
  readonly words: Pick<ComposerWords["delivery"], "plain" | "unsupported">;
}): ReactNode {
  return (
    <>
      {plainNotice.length > 0 ? (
        <p className={`text-sm ${mutedTone}`}>
          {plainWords.before}
          {MODE_LABELS[plainMode]}
          {plainWords.between}
          {titlesOf(plainNotice)}
          {plainWords.after[oneOrMany(plainNotice)]}
        </p>
      ) : null}
      {deaf ? (
        <p className={`text-sm ${failedTone}`}>
          {titlesOf(unsupportedOptions)}
          {hasOutlineAnswers ? (
            deafOutlineMessage
          ) : (
            <>
              {COMPOSER_WORDS.delivery.deaf[oneOrMany(unsupportedOptions)]}
              {noDeliveryReasons(unsupportedOptions)}
            </>
          )}
        </p>
      ) : unsupported ? (
        <p className={`text-sm ${failedTone}`}>
          {titlesOf(unsupportedOptions)}
          {unsupportedWords.before[oneOrMany(unsupportedOptions)]}
          {outboundMode === undefined ? null : MODE_LABELS[outboundMode]}
          {}
          {hasOutlineAnswers && alternatives.length > 0 ? null : unsupportedWords.after}
          {alternativeDeliveryText(alternatives, unsupportedWords.instead)}
          {inThread ? unsupportedWords.thread : null}
        </p>
      ) : null}
    </>
  );
}
