import type { ComponentPropsWithRef, ReactNode } from "react";
import { Link } from "../forms/Link";

export interface InlineRowProps {
  readonly layout: "inline";
  readonly issueKey: string;
  readonly title: string;
  readonly href: string;
  readonly onTitleClick?: ComponentPropsWithRef<"a">["onClick"];
  readonly linkData?: Readonly<Record<`data-${string}`, string>>;
  readonly children: ReactNode;
}

export function InlineRow({ layout, issueKey, title, href, onTitleClick, linkData, children }: InlineRowProps) {
  return (
    <div
      className="flex min-w-0 flex-1 basis-full items-center gap-x-3 sm:basis-0"
      data-row-layout={layout}
    >
      <Link
        {...linkData}
        className="flex min-w-0 flex-1 font-medium text-link! hover:text-link-hover! hover:no-underline!"
        data-row-part="title"
        href={href}
        onClick={onTitleClick}
      >
        <span className="min-w-0 flex-1 truncate">
          {issueKey} · {title}
        </span>
      </Link>
      {children}
    </div>
  );
}
