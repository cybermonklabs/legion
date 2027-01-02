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

import { timeTitle } from "../../components/list/age";
import { withDrawnAddress } from "./file-address";
import { HELD_IMAGE_SOURCE } from "./held-markdown";
import type { MarkdownEngine } from "./markdown-engine";
import { reconcileMarkdown } from "./reconcile-markdown";
import {
  buildDispatchReference,
  pendingPictureSpec,
  pictureReference,
  referenceHref,
} from "./routes";
import { SEARCH_HIGHLIGHT_ATTRIBUTE } from "./search-highlight";
import {
  instantOf,
  isTimeAddress,
  saysAgo,
  TIME_AGO_ATTRIBUTE,
  TIME_LINK_ATTRIBUTE,
} from "./time-link";

function pictureSerializer(schema: Schema, held = false): DOMSerializer {
  const base = DOMSerializer.fromSchema(schema);
  const image = base.nodes.image;
  if (image === undefined) {
    return base;
  }
  return new DOMSerializer(
    {
      ...base.nodes,
      image: (stored) => {
        const node = withDrawnAddress(stored);
        const pending = pendingPictureSpec(node.attrs);
        if (pending !== undefined) return pending;
        const picture = pictureReference(node.attrs);
        if (picture === undefined) {
          const spec = image(node);
          if (!held || !Array.isArray(spec)) return spec;
          const pictureSpec = spec[0] === "a" ? spec[2] : spec;
          if (!Array.isArray(pictureSpec) || pictureSpec[0] !== "img") return spec;
          const heldPicture = [
            "img",
            { ...pictureSpec[1], [HELD_IMAGE_SOURCE]: pictureSpec[1]?.src, src: null },
          ] as const;
          return pictureSpec === spec ? heldPicture : ["a", spec[1], heldPicture];
        }
        const { named, route } = picture;
        const placeholder = {
          "data-dispatch-picture": buildDispatchReference(route),
          "data-picture-caption": picture.caption,
          "data-picture-title": node.attrs.title || null,
        };
        const anchor = linkedImageAnchor(node);
        if (anchor !== undefined) {
          return ["a", anchor, ["span", placeholder]];
        }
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
              ...(saysAgo(href) ? { [TIME_AGO_ATTRIBUTE]: "" } : {}),
              datetime: instant,
              title: timeTitle(new Date(instant)),
            },
            0,
          ];
    },
  });
}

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
    serialize: proof.serializeMarkdown,
    reconcile: reconcileMarkdown,
    draw(tree) {
      try {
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
