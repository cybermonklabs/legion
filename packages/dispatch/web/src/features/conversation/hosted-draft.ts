import type { DraftParties } from "../refs/draft-party-markdown";
import type { DraftPartyReader } from "../refs/draft-party-reader";
import { openingSeeds, type SeededMention, withoutOpeningSeeds } from "./composer-draft";
import type { DraftHost } from "./useComposerMoves";

export interface PreparedComment {
  readonly body: string;
  readonly parties: DraftParties;
  readonly refusal: string | null;
}

export interface HostDraft extends DraftHost {
  readonly starting: string;
  readonly onChange: (body: string) => void;
  readonly prepareComment?: (body: string, reader: DraftPartyReader) => PreparedComment;
}

export function prepareHostedComment(
  host: HostDraft | undefined,
  draft: string,
  reader: DraftPartyReader | undefined,
  seeds: readonly SeededMention[]
): PreparedComment | undefined {
  if (host?.prepareComment === undefined || reader === undefined) return undefined;
  const [seed] = openingSeeds(draft, seeds);
  if (seed === undefined) return host.prepareComment(draft, reader);
  const prose = withoutOpeningSeeds(draft, seeds);
  return host.prepareComment(prose === "" ? seed.text : `${seed.text}\n\n${prose}`, reader);
}
