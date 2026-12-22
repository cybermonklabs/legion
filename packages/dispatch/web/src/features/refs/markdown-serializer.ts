import {
  DISPLAY_HIGHLIGHT_MARK,
  DOMSerializer,
  documentFromJSON,
  linkedImageAnchor,
  type RenderSpecWithAttrs,
  Schema,
} from "@legion/proof-editor/display";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import type { HeadlessProofEditor } from "@legion/proof-editor/headless";

import { HELD_IMAGE_SOURCE } from "./held-markdown";
import type { MarkdownEngine } from "./markdown-engine";
import {
  buildDispatchReference,
  pendingPictureSpec,
  pictureReference,
  referenceHref,
} from "./routes";
import { SEARCH_HIGHLIGHT_ATTRIBUTE } from "./search-highlight";
import { timeTitle } from "./Timestamp";
import { instantOf, isTimeAddress, TIME_LINK_ATTRIBUTE } from "./time-link";

/**
 * The half of the Markdown engine written against ProseMirror's own classes, behind the same
 * `import()` as the headless editor it serializes for (`markdown-engine.ts`, `loadEngine`): a
 * `DOMSerializer` cannot be built before that editor's schema exists, so parsing `prosemirror-
 * model` on the first route - a quarter of a megabyte, for a page that may render no Markdown at
 * all before the reader asks for some - buys nothing. `MarkdownBody`'s `appendNode`, called by
 * `buildBlockInSlices`, opens a node with `renderSpec`. That static method comes from the engine
 * so a surface can call it without importing the library on the first route. The display
 * schema a tree the server sent is drawn into (`displaySchemaOf`) and the drawing itself
 * (`buildEngine`'s `draw`) are built here for the same reason again: both name `Schema`, and
 * neither can run before the editor's own schema exists.
 */

/**
 * Proof's DOM serializer, except for a pending picture (`pendingPictureSpec`) and a picture
 * whose address is a Dispatch reference
 * (`pictureReference` in `routes.ts`, the reading `pictureView` shares): the browser cannot fetch
 * `dispatch://`, so an `image` node naming an artifact, at a version or not
 * (`![shot.png](dispatch://KEY/artifact/shot-png@v1)`, the syntax a pasted picture is written in,
 * or `![shot.png](dispatch://KEY/artifact/shot-png)`, its latest version) becomes an empty link to
 * the artifact's page, marked `data-dispatch-picture` and captioned by its `alt` or the
 * artifact's slug, for `collectPictureAnchors` to hand to a `DispatchPicture`
 * (`useRenderedMarkdown`). One that names something other than an artifact is a reference like
 * any other and becomes a link `collectReferenceAnchors` titles. A picture on another website, or
 * another address that is neither pending nor a reference, is serialized as Proof serializes it,
 * which puts a linked picture inside its link's anchor.
 *
 * A Dispatch picture whose node holds a link (`[![shot.png](dispatch://…@v1)](https://u.com)`)
 * goes inside the anchor Proof draws around a linked picture, as an empty `<span>` placeholder
 * marked the same way, so no anchor holds another; the `DispatchPicture` in it is then the link's
 * (`PictureAnchor.linked`). A link whose address no text link would draw has no anchor, and the
 * picture is serialized as an unlinked one.
 */
function pictureSerializer(schema: Schema, held = false): DOMSerializer {
  const base = DOMSerializer.fromSchema(schema);
  const image = base.nodes.image;
  if (image === undefined) {
    return base;
  }
  return new DOMSerializer(
    {
      ...base.nodes,
      image: (node) => {
        const pending = pendingPictureSpec(node.attrs);
        if (pending !== undefined) return pending;
        const picture = pictureReference(node.attrs);
        if (picture === undefined) {
          const spec = image(node);
          // Setting an image's source can fetch even before its node reaches the page.
          if (held && Array.isArray(spec) && spec[0] === "img") {
            return ["img", { ...spec[1], [HELD_IMAGE_SOURCE]: spec[1]?.src, src: null }];
          }
          return spec;
        }
        const { named, route } = picture;
        const placeholder = {
          "data-dispatch-picture": buildDispatchReference(route),
          "data-picture-caption": picture.caption,
        };
        // Proof draws a linked picture inside its link's anchor (`linkedImageAnchor`, which holds
        // a text link's protections), and a link no text link would draw as the picture alone.
        const anchor = linkedImageAnchor(node);
        if (anchor !== undefined) {
          return ["a", anchor, ["span", placeholder]];
        }
        // The gate every sink of a typed reference goes through (`appHref`): a picture whose
        // reference names no artifact, and one whose route opens no page of this dashboard,
        // keeps the address its author wrote rather than a path that opens nothing.
        const href = named === undefined ? undefined : referenceHref(route);
        if (href === undefined) {
          return ["a", { href: picture.source }];
        }
        return ["a", { ...placeholder, href }];
      },
    },
    base.marks
  );
}

/**
 * `base`, except for a link to a time the command bar's agent wrote
 * (`[5 days ago](dispatch-time:2026-11-18T11:35:00Z)`, `dispatch-time.tsx`): a `<time>` of the
 * instant its address names, showing the link's words, with the instant whole on hover as every
 * other time the page draws in words has it (`Timestamp`). An address that names no instant draws
 * the words alone. Either carries `TIME_LINK_ATTRIBUTE`, by which a body drawn with chips finds a
 * time link whose words are an issue's key (`MarkdownBody`). Every other link is serialized as
 * `base` serializes it: Proof's link sanitizer would draw a time's address as an empty link back
 * to the page.
 */
function timeSerializer(base: DOMSerializer): DOMSerializer {
  const link = base.marks.link;
  if (link === undefined) {
    return base;
  }
  return new DOMSerializer(base.nodes, {
    ...base.marks,
    link: (mark, inline) => {
      const href: unknown = mark.attrs.href;
      if (!isTimeAddress(href)) {
        return link(mark, inline);
      }
      const instant = instantOf(href);
      return instant === undefined
        ? ["span", { [TIME_LINK_ATTRIBUTE]: "" }, 0]
        : [
            "time",
            {
              [TIME_LINK_ATTRIBUTE]: "",
              datetime: instant,
              title: timeTitle(new Date(instant)),
            },
            0,
          ];
    },
  });
}

/** Proof's schema with the search highlight beside its own marks, which is what a tree the
 *  server sent is drawn into: a snippet's tree carries that mark over every run the search
 *  matched, and `Node.fromJSON` refuses a mark its schema does not know. It draws as a `<mark>`
 *  the surface styles itself (`MarkdownPreview`'s `highlightClassName`), so one serializer
 *  serves every surface. Every other node and mark is Proof's own, so a document of either
 *  schema serializes identically. */
function displaySchemaOf(schema: Schema): Schema {
  return new Schema({
    marks: schema.spec.marks.addToEnd(DISPLAY_HIGHLIGHT_MARK, {
      toDOM: () => ["mark", { [SEARCH_HIGHLIGHT_ATTRIBUTE]: "" }],
    }),
    nodes: schema.spec.nodes,
    topNode: schema.spec.topNode,
  });
}

export function buildEngine(proof: HeadlessProofEditor): MarkdownEngine {
  const displaySchema = displaySchemaOf(proof.schema);
  return {
    displaySchema,
    schema: proof.schema,
    renderSpec: DOMSerializer.renderSpec as RenderSpecWithAttrs,
    heldSerializer: timeSerializer(pictureSerializer(displaySchema, true)),
    serializer: timeSerializer(pictureSerializer(displaySchema)),
    draw(tree) {
      try {
        // Built node by node rather than through `Node.fromJSON`, for the reason
        // `@legion/proof-editor/document-json` gives: that checks every attribute against the
        // type its schema declares, and a value this page's own parser writes can fail the
        // check - milkdown writes `title: null` for an image with no title, where `image.title`
        // validates as a string. Go's reading of a text is that same document, so it carries
        // the same attribute, and the check is for JSON from somewhere else than these two
        // readers. `DisplayTree` is the same JSON `DocumentJSON` describes - one ProseMirror
        // node - typed openly because a response carries whatever the server's schema wrote.
        const node = tree as unknown as DocumentJSON;
        return documentFromJSON(displaySchema, node);
      } catch (error) {
        console.error("Drawing a stored text, the server's tree does not fit the schema", error);
        return undefined;
      }
    },
    parse(markdown, softBreaks = "space", rawHtml = "refuse") {
      try {
        return proof.parseMarkdown(markdown, softBreaks, rawHtml);
      } catch {
        return undefined;
      }
    },
  };
}
