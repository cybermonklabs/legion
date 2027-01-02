import { expect, test } from "bun:test";

import { sourcePlace } from "./pressed-place";

const PLACES: readonly {
  readonly what: string;
  readonly source: string;
  readonly drawn: string;
  readonly at: number;
  readonly place: number;
}[] = (() => {
  const link = {
    drawn: "See the docs first, then act",
    source: "See [the docs](https://example.com/docs) first, then act",
  };
  const reference = {
    drawn: "Read The second issue then act",
    source: "Read dispatch://CORE-2 then act",
  };
  const paragraphs = {
    drawn: "First words.Second words.",
    source: "First words.\n\nSecond words.",
  };
  const twice = { drawn: "a cat and a cat", source: "**a cat** and a cat" };
  return [
    { at: 9, drawn: "The map helps.", place: 9, source: "The map helps.", what: "plain words" },
    {
      at: paragraphs.drawn.indexOf("Second") + 2,
      drawn: paragraphs.drawn,
      place: paragraphs.source.indexOf("Second") + 2,
      source: paragraphs.source,
      what: "the second paragraph",
    },
    { at: 4, drawn: "A bold word", place: 6, source: "A **bold** word", what: "bold words" },
    {
      at: twice.drawn.lastIndexOf("cat") + 1,
      drawn: twice.drawn,
      place: twice.source.lastIndexOf("cat") + 1,
      source: twice.source,
      what: "the second of two like words",
    },
    {
      at: link.drawn.indexOf("then") + 1,
      drawn: link.drawn,
      place: link.source.indexOf("then") + 1,
      source: link.source,
      what: "words after a link",
    },
    {
      at: reference.drawn.indexOf("then") + 1,
      drawn: reference.drawn,
      place: reference.source.indexOf("then") + 1,
      source: reference.source,
      what: "words after a reference drawn as its title",
    },
    { at: 11, drawn: "A bold word", place: 15, source: "A **bold** word", what: "their end" },
    {
      at: 12,
      drawn: "A bold word.",
      place: 16,
      source: "A **bold** word.",
      what: "the end of a sentence",
    },
    {
      at: 10,
      drawn: "Same line.\nSame line.\nSame line.",
      place: 10,
      source: "Same line.\n\nSame line.\n\nSame line.",
      what: "the first of three like lines",
    },
    {
      at: 21,
      drawn: "Same line.\nSame line.\nSame line.",
      place: 22,
      source: "Same line.\n\nSame line.\n\nSame line.",
      what: "the second of three like lines",
    },
    { at: 0, drawn: "", place: 0, source: "", what: "no words" },
  ];
})();

for (const { what, source, drawn, at, place } of PLACES) {
  test(`a press in ${what} stands at the same character of the field's text`, () => {
    expect(sourcePlace(source, drawn, at)).toBe(place);
  });
}
