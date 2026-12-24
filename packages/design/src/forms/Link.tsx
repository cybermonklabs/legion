import type { ComponentPropsWithRef } from "react";
import { Status } from "./Status";
import type { StatusValue } from "./types";

export type LinkProps = ComponentPropsWithRef<"a"> & { readonly prose?: boolean };

/** A native anchor with the shared link and focus treatment. */
export function Link({ prose = false, className, ...props }: LinkProps) {
  return (
    <a
      {...props}
      className={`text-accent ${prose ? "underline" : "no-underline hover:underline focus-visible:underline"} ${className ?? ""}`}
      data-design-focus=""
    />
  );
}

export type IssueLinkProps = Omit<LinkProps, "children" | "title"> & {
  readonly issueKey: string;
  readonly title: string;
  readonly status?: StatusValue;
};

export function IssueLink({ issueKey, title, status, className, ...props }: IssueLinkProps) {
  return (
    <Link {...props} className={`inline-flex items-center gap-1 ${className ?? ""}`}>
      {status === undefined ? null : <Status value={status} />}
      <span className="font-medium tabular-nums">{issueKey}</span> <span>{title}</span>
    </Link>
  );
}

export type PullRequestLinkProps = Omit<LinkProps, "children" | "title"> & {
  readonly repo: string;
  readonly number: number;
  readonly title: string;
};

export function PullRequestLink({
  repo,
  number,
  title,
  className,
  ...props
}: PullRequestLinkProps) {
  return (
    <Link {...props} className={`inline-flex items-center gap-1 ${className ?? ""}`}>
      <span className="font-medium tabular-nums">{`${repo}#${number}`}</span> <span>{title}</span>
    </Link>
  );
}
