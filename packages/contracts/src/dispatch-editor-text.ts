export type DocumentMarkJSON = {
  readonly type: string;
  readonly attrs?: Record<string, unknown>;
};

export type DocumentJSON = {
  readonly type: string;
  readonly attrs?: Record<string, unknown>;
  readonly content?: readonly DocumentJSON[];
  readonly marks?: readonly DocumentMarkJSON[];
  readonly text?: string;
};

export type TextPlace = "whole" | "opening" | "inside";

export interface TextContext {
  readonly place: TextPlace;
  readonly footnotes?: readonly string[];
}

export interface TextPiece extends TextContext {
  readonly markdown: string;
  readonly source: "sent" | "stored";
  readonly writeBack?: boolean;
}

export interface TextRun<Block = DocumentJSON> extends TextContext {
  readonly blocks: readonly Block[];
  readonly before?: readonly Block[];
  readonly everyEscape?: boolean;
  readonly readBack?: boolean;
}

export interface TextCounts {
  readonly elements: number;
  readonly nodes: number;
  readonly cells: number;
}

export interface SourceBlock {
  readonly path: string;
  readonly type: string;
  readonly id: string | null;
  readonly from: number;
  readonly to: number;
  readonly attributes?: Readonly<Record<string, string>>;
}

export interface BrokenBlock {
  readonly type: string;
  readonly id: string | null;
  readonly line: number;
  readonly rule: string;
  readonly broke: string;
}

export type TextRefusalKind = "html" | "schema" | "elements" | "cells" | "row" | "typed";

export interface WideRow {
  readonly cells: number;
  readonly width: number;
  readonly opening: string;
}

export interface RefusedTypedBlock {
  readonly name: string;
  readonly attributes: Readonly<Record<string, string>>;
  readonly line: number;
}

export interface RefusedPlace {
  readonly index: number;
  readonly from: number;
  readonly to: number;
}

export interface TextRefusal {
  readonly kind: TextRefusalKind;
  readonly reason: string;
  readonly row?: WideRow;
  readonly typed?: RefusedTypedBlock;
  readonly block?: RefusedPlace;
}

interface ReadText<Block> {
  readonly blocks: readonly Block[];
  readonly starts: readonly number[];
  readonly links: boolean;
  readonly counts: TextCounts;
  readonly source: readonly SourceBlock[];
  readonly broken: readonly BrokenBlock[];
}

export type TextReading<Block = DocumentJSON> =
  | (ReadText<Block> & { readonly kind: "answered"; readonly written?: TextWriting<Block> })
  | (ReadText<Block> & { readonly kind: "open"; readonly refused?: TextRefusal })
  | (ReadText<Block> & { readonly kind: "refused"; readonly refused: TextRefusal });

export interface BlockOffset {
  readonly id: string;
  readonly type: string;
  readonly from: number;
  readonly to: number;
}

interface WrittenText {
  readonly kind: "written";
  readonly markdown: string;
  readonly starts: readonly number[];
  readonly offsets: readonly BlockOffset[];
}

interface ReadBack<Block> {
  readonly counts: TextCounts;
  readonly read?: readonly Block[];
}

export type TextWriting<Block = DocumentJSON> =
  | { readonly kind: "refused"; readonly reason: string }
  | (WrittenText & ReadBack<Block> & { readonly same: true })
  | (WrittenText & ReadBack<Block> & { readonly same: false; readonly misread: string })
  | (WrittenText & { readonly same: false; readonly unreadable: string });

export interface ReadPiecesRequest {
  readonly op: "read-pieces";
  readonly pieces: readonly TextPiece[];
}

export interface ReadPiecesAnswer<Block = DocumentJSON> {
  readonly readings: readonly TextReading<Block>[];
}

export interface WriteRunsRequest {
  readonly op: "write-runs";
  readonly runs: readonly TextRun[];
}

export interface WriteRunsAnswer<Block = DocumentJSON> {
  readonly writings: readonly TextWriting<Block>[];
}
