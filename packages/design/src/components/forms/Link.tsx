import type { ComponentPropsWithRef, ReactElement } from "react";
import { FOCUS_RING_CLASS } from "../recipes";
import { Status } from "./Status";
import type { StatusValue } from "./types";

export type LinkProps = ComponentPropsWithRef<"a"> & {
  prose?: boolean;
  render?: (props: ComponentPropsWithRef<"a">) => ReactElement;
};

/** A native anchor, or a host-rendered routing anchor, with the shared link and focus treatment. */
export function Link({ prose = false, render, className, ...props }: LinkProps) {
  const anchorProps: ComponentPropsWithRef<"a"> = {
    ...props,
    className: [
      "text-accent",
      FOCUS_RING_CLASS,
      prose ? "underline" : "no-underline hover:underline focus-visible:underline",
      className,
    ]
      .filter(Boolean)
      .join(" "),
  };
  return render ? render(anchorProps) : <a {...anchorProps} />;
}

export type IssueLinkProps = Omit<LinkProps, "children" | "title"> & {
  issueKey: string;
  title: string;
  status?: StatusValue;
};

/** One link containing, in order, the optional status, the issue key and its title. */
export function IssueLink({ issueKey, title, status, className, ...props }: IssueLinkProps) {
  return (
    <Link
      {...props}
      className={["inline-flex items-center gap-1", className].filter(Boolean).join(" ")}
    >
      {status && <Status value={status} compact />}
      {status && " "}
      <span className="tabular-nums font-medium">{issueKey}</span>
      {" "}
      <span>{title}</span>
    </Link>
  );
}

export type PullRequestLinkProps = Omit<LinkProps, "children" | "title"> & {
  repo: string;
  number: number;
  title: string;
};

/** One link containing the repository and pull-request number, then its title. */
export function PullRequestLink({ repo, number, title, className, ...props }: PullRequestLinkProps) {
  return (
    <Link
      {...props}
      className={["inline-flex items-center gap-1", className].filter(Boolean).join(" ")}
    >
      <span className="tabular-nums font-medium">{`${repo}#${number}`}</span>
      {" "}
      <span>{title}</span>
    </Link>
  );
}
