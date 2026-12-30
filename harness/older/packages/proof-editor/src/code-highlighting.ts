export interface CodeToken {
  from: number;
  to: number;
  style: string;
}

export type CodeHighlighter = (
  text: string,
  language: string,
  draw: (tokens: readonly CodeToken[] | undefined) => void
) => () => void;
