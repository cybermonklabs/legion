/** A script or a stylesheet the rules read: its path, with `/`, and its text. */
export interface SourceFile {
  readonly path: string;
  readonly text: string;
}
