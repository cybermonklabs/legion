import type { DraftParties } from "../refs/draft-party-markdown";
import type { DraftPartyReader } from "../refs/draft-party-reader";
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
