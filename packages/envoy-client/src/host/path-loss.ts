import { messageFor } from "../errors";
import type { RecordView } from "./records";
import {
  missingSince,
  type NativeSessionPayload,
  PATH_LOSS,
  type ReplacedSession,
  type SessionPath,
} from "./records-native";
import { openSavedLines, type SavedLines, type SavedLinesSetup } from "./saved-cards";
import { leftBehindWords } from "./session-mail-words";

const hasOpenMail = ({ path, connectedAt, owesNoLoss, answer }: ReplacedSession): boolean =>
  owesNoLoss !== true &&
  (path === "native" || connectedAt !== undefined) &&
  (answer === undefined || answer.answer === "later" || answer.answer === "unknown");

export function newPathAnswer(
  { binding: { sessionId }, native }: RecordView,
  path: SessionPath,
  pathPlace: number | null
): NativeSessionPayload | undefined {
  const last = native.pathAnswer;
  const place = pathPlace ?? (path === "native" ? last?.place : undefined);
  if (place === undefined || (last?.path === path && last.place === place)) return undefined;
  const pathAnswer = { path, place };
  const stoodOnNative = native.connectedAt !== undefined || native.list !== undefined;
  const stoodOn = last?.path ?? (stoodOnNative ? "native" : undefined);
  const isPutBack = path === "relay" && place === 0;
  const isLost = isPutBack || (last !== undefined && place < last.place);
  const lost = [
    ...(stoodOn !== undefined && stoodOn !== path && isLost
      ? [
          leftBehindWords(
            sessionId,
            sessionId,
            stoodOn === "native" ? missingSince(native) : undefined
          ),
        ]
      : []),
    ...(isPutBack && stoodOn !== "relay" ? native.replaced.filter(hasOpenMail) : []).map(
      (earlier) => leftBehindWords(earlier.session, sessionId, missingSince(earlier))
    ),
  ];
  if (lost.length === 0) return { pathAnswer };
  const id = PATH_LOSS + crypto.randomUUID();
  return { pathAnswer, notices: [{ id, text: lost.join(" ") }] };
}

export type OnPath = (session: string, path: SessionPath, place: number | null) => void;

type PathAnswer = readonly [path: SessionPath, place: number | null];

interface LossRecords {
  readonly view: () => Promise<RecordView>;
  readonly save: (answer: NativeSessionPayload) => Promise<void>;
  readonly noticed: () => void;
  readonly failed: (error: unknown) => void;
}

export function savesPathAnswers(host: LossRecords): (...answer: PathAnswer) => void {
  let last: Promise<void> = Promise.resolve();
  const take = async (path: SessionPath, place: number | null): Promise<void> => {
    const answer = newPathAnswer(await host.view(), path, place);
    if (answer === undefined) return;
    await host.save(answer);
    if (answer.notices !== undefined) host.noticed();
  };
  return (...answer) => {
    last = last.then(() => take(...answer)).catch(host.failed);
  };
}

export interface RelayLosses {
  readonly onPath: OnPath;
  open(session: string, records: SavedLinesSetup & Pick<LossRecords, "save">): void;
  close(): void;
}

export function createRelayLosses(): RelayLosses {
  const early = new Map<string, readonly PathAnswer[]>();
  let current:
    | { readonly session: string; readonly take: OnPath; readonly lines: SavedLines }
    | undefined;
  const close = (): void => {
    void current?.lines.close();
    current = undefined;
  };
  const onPath: OnPath = (session, path, place) => {
    if (current?.session === session) current.take(session, path, place);
    else early.set(session, [...(early.get(session) ?? []), [path, place]]);
  };
  return {
    onPath,
    open(session, { save, ...setup }) {
      close();
      const lines = openSavedLines(setup);
      const saves = savesPathAnswers({
        view: setup.view,
        save,
        noticed: lines.showLosses,
        failed: (error) =>
          setup.log(`envoy: the sign-in's number was not saved: ${messageFor(error)}`),
      });
      current = { session, lines, take: (_session, path, place) => saves(path, place) };
      lines.show();
      lines.showLosses();
      for (const answer of early.get(session) ?? []) saves(...answer);
      early.delete(session);
    },
    close,
  };
}
