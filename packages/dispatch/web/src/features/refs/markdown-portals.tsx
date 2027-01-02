import type { ComponentType, ReactNode } from "react";
import { createPortal } from "react-dom";
import type { AskBlockHost } from "../doc/typed-block-drawing";
import { readAuthoredAttributes } from "./authored-attributes";
import { DispatchPicture, FramedPicture, type PictureAnchor } from "./DispatchPicture";
import { type ReferenceAnchor, RefLink } from "./RefLink";
import { portalKey, type TimedParagraphHost } from "./standalone-paragraphs";

export interface PortalledParts {
  readonly asks: readonly AskBlockHost[];
  readonly Card: ComponentType<{ host: AskBlockHost }> | undefined;
  readonly paragraphs: readonly TimedParagraphHost[];
  readonly pictures: readonly PictureAnchor[];
  readonly pictureVariant: "block" | "framed" | "inline";
  readonly preserving: boolean;
  readonly references: readonly ReferenceAnchor[];
}

export function MarkdownPortals({
  asks,
  Card,
  paragraphs,
  pictures,
  pictureVariant,
  preserving,
  references,
}: PortalledParts): ReactNode {
  return (
    <>
      {references.map(
        ({
          address,
          anchor,
          host,
          holdsPicture,
          key,
          marked,
          nativeHref,
          reads,
          route,
          text,
          wordsKept,
        }) =>
          createPortal(
            <RefLink
              address={address}
              anchor={anchor}
              holdsPicture={holdsPicture}
              marked={marked}
              nativeHref={nativeHref}
              readAuthoredAttributes={readAuthoredAttributes}
              reads={reads}
              route={route}
              text={text}
              wordsKept={wordsKept}
            />,
            host,
            preserving ? `ref-${portalKey(host)}` : key
          )
      )}
      {pictures.map((picture) =>
        createPortal(
          picture.route === undefined ? (
            <FramedPicture
              caption={picture.caption}
              linked={picture.linked}
              linkRoute={picture.linkRoute}
              src={picture.src}
            />
          ) : (
            <DispatchPicture
              caption={picture.caption}
              inText
              linked={picture.linked}
              linkRoute={picture.linkRoute}
              route={picture.route}
              variant={pictureVariant}
            />
          ),
          picture.anchor,
          preserving ? `picture-${portalKey(picture.anchor)}` : picture.key
        )
      )}
      {Card === undefined
        ? null
        : asks.map((host) => (
            <Card host={host} key={preserving ? portalKey(host.header) : host.key} />
          ))}
      {paragraphs.map(({ element, ordinal, paragraph, readAfter }) =>
        createPortal(
          paragraph.children(ordinal, readAfter),
          element,
          `paragraph-${portalKey(element)}`
        )
      )}
    </>
  );
}
