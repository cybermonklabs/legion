import { expect, test } from "bun:test";

import { MARKDOWN_FORMATTED_BYTES, TEXT_FILE_BYTES } from "./file-bounds";
import { markdownAsText, pictureTooLarge, tableTooLarge, textTooLarge } from "./file-words";

test("a size and a limit that print alike print as byte counts", () => {
  expect(textTooLarge(TEXT_FILE_BYTES + 1, TEXT_FILE_BYTES)).toBe(
    "This file is 5,242,881 bytes. Dispatch shows text files up to 5,242,880 bytes."
  );
  expect(markdownAsText(MARKDOWN_FORMATTED_BYTES + 1, MARKDOWN_FORMATTED_BYTES)).toBe(
    "This Markdown file is 1,048,577 bytes. Dispatch formats Markdown files up to 1,048,576 bytes, so it shows the text."
  );
  expect(tableTooLarge(TEXT_FILE_BYTES + 1, TEXT_FILE_BYTES)).toBe(
    "This file is 5,242,881 bytes. Dispatch draws tables from files up to 5,242,880 bytes."
  );
});

test("a size and a limit that print apart keep their short form", () => {
  expect(textTooLarge(6 * 1024 * 1024, TEXT_FILE_BYTES)).toBe(
    "This file is 6.0 MB. Dispatch shows text files up to 5.0 MB."
  );
});

test("an SVG or BMP file over the limit is called a picture", () => {
  expect(pictureTooLarge(6 * 1024 * 1024, TEXT_FILE_BYTES)).toBe(
    "This picture is 6.0 MB. Dispatch draws SVG and BMP pictures up to 5.0 MB."
  );
  expect(pictureTooLarge(TEXT_FILE_BYTES + 1, TEXT_FILE_BYTES)).toBe(
    "This picture is 5,242,881 bytes. Dispatch draws SVG and BMP pictures up to 5,242,880 bytes."
  );
});
