import type * as React from "react";
import { type ReactElement as Element, type FC, type JSX, memo } from "react";
import type { Display, Draw } from "./prop-types";

type MaybeElement = Element | null;

interface SharedProps {
  detail?: Display;
}

interface PanelProps extends SharedProps {
  heading: React.ReactElement;
  decoration: JSX.Element;
  disclosure: MaybeElement;
  renderLabel: Draw;
  renderHint(): React.ReactNode;
}

export const Panel: FC<PanelProps> = ({
  detail,
  heading,
  decoration,
  disclosure,
  renderLabel,
  renderHint,
}) => (
  <section>
    {heading}
    {decoration}
    {detail}
    {disclosure}
    {renderLabel("Ready")}
    {renderHint()}
  </section>
);

type BannerProps =
  | { kind: "plain"; title: string }
  | {
      kind: "emphasized";
      emphasis: string | JSX.Element;
    };

export const Banner = memo(function Banner(props: BannerProps & { visible: boolean }) {
  if (!props.visible) return null;
  return <div>{props.kind === "plain" ? props.title : props.emphasis}</div>;
});
