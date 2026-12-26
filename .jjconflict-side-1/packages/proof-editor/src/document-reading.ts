import { DOMSerializer, type Node as ProseMirrorNode } from "prosemirror-model";

export interface ParagraphReading {
  emphasized: string[];
  strong: string[];
  struck: string[];
  text: string;
}

export interface DocumentReading {
  tables: string[][][];
  paragraphs: ParagraphReading[];
}

function texts(element: Element, selector: string): string[] {
  return [...element.querySelectorAll(selector)].map((found) => found.textContent ?? "");
}

export function readDocument(doc: ProseMirrorNode, document: Document): DocumentReading {
  const root = document.createElement("div");
  root.appendChild(
    DOMSerializer.fromSchema(doc.type.schema).serializeFragment(doc.content, { document })
  );
  return {
    tables: [...root.querySelectorAll("table")].map((table) =>
      [...table.querySelectorAll("tr")].map((row) => texts(row, "th, td"))
    ),
    paragraphs: [...root.querySelectorAll("p")].map((paragraph) => ({
      emphasized: texts(paragraph, "em"),
      strong: texts(paragraph, "strong"),
      struck: texts(paragraph, "del"),
      text: (paragraph.textContent ?? "").replace(/\s+/g, " ").trim(),
    })),
  };
}
