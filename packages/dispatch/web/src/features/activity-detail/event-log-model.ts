export type LogTone = "bad" | "done" | "plain";

export interface LogWords {
  readonly text: string;
  readonly tone: LogTone;
}

export interface LogWho {
  readonly label: string;
  readonly title?: string;
  readonly to?: string;
}

export interface LogEntry {
  readonly at: string;
  readonly author: string;
  readonly id: string;
  readonly kind: string;
  readonly person: boolean;
  readonly who: LogWho;
  readonly words: LogWords;
}

export interface LogMore {
  readonly busy: boolean;
  readonly failed: boolean;
  readonly onMore: () => void;
}
