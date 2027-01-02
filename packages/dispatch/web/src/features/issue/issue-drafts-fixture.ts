import type { Issue } from "@legion/contracts";
import { act, type RenderHookResult, renderHook } from "@testing-library/react";
import { type ComponentType, createElement, Fragment, type PropsWithChildren } from "react";
import {
  type IssueDrafts,
  type IssueUpdateInput,
  type IssueUpdateMutation,
  useIssueDrafts,
} from "./useIssueDrafts";

export const startIssue: Issue = {
  advances: [],
  advances_revision: 0,
  assignee: null,
  blocked_by: [],
  needs: [],
  claim: null,
  closed_at: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  decisions_artifact_id: "",
  due_date: null,
  external_links: [],
  key: "CORE-1",
  labels: [],
  last_seq: 250,
  number: 1,
  parent: null,
  plan_artifact_id: "",
  primary_artifact_id: "artifact-1",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  project: "CORE",
  rank: "U",
  repo: null,
  resolved_repo: null,
  route: null,
  status: "todo",
  title: "Review the spec",
  updated_at: "2026-09-09T00:00:00Z",
  verification_artifact_id: "",
};

interface HookProps {
  issue: Issue;
  updateIssue: IssueUpdateMutation;
}

type MountDraftHook = (props: HookProps) => RenderHookResult<IssueDrafts, HookProps>;

function mountDraftHook(initialProps: HookProps, wrapper?: ComponentType<PropsWithChildren>) {
  return renderHook(({ issue, updateIssue }: HookProps) => useIssueDrafts(issue, updateIssue), {
    container: document.createElement("div"),
    initialProps,
    wrapper,
  });
}

export function reuseDraftHookRoot(): MountDraftHook {
  let key = 0;
  const Wrapper = ({ children }: PropsWithChildren) => createElement(Fragment, { key }, children);
  let root: RenderHookResult<IssueDrafts, HookProps> | undefined;
  return (props) => {
    if (root === undefined) {
      root = mountDraftHook(props, Wrapper);
    } else {
      key += 1;
      root.rerender(props);
    }
    return root;
  };
}

export class Session {
  readonly received: IssueUpdateInput[] = [];
  readonly updateIssue: IssueUpdateMutation = {
    mutate: (input) => {
      this.received.push(input);
      this.updateIssue.variables = input;
    },
    retry: () => {
      const { variables } = this.updateIssue;
      if (variables !== undefined) this.updateIssue.mutate(variables);
    },
    variables: undefined,
  };
  issue = startIssue;
  out: IssueUpdateInput | null = null;
  private readonly hook: RenderHookResult<IssueDrafts, HookProps>;

  constructor(mount: MountDraftHook = mountDraftHook) {
    this.hook = mount({ issue: this.issue, updateIssue: this.updateIssue });
  }

  get drafts(): IssueDrafts {
    return this.hook.result.current;
  }

  step(action: () => void): IssueUpdateInput[] {
    const before = this.received.length;
    act(action);
    const sent = this.received.slice(before);
    const last = sent.at(-1);
    if (last !== undefined) this.out = last;
    return sent;
  }

  type(value: string): IssueUpdateInput[] {
    return this.step(() => this.drafts.writeTitle(value));
  }

  end(): IssueUpdateInput[] {
    return this.step(() => this.drafts.requestTitleSubmit());
  }

  escape(): IssueUpdateInput[] {
    return this.step(() => this.drafts.discardTitle());
  }

  hideAsks(): boolean {
    const { drafts } = this;
    return drafts.title.trim() !== "" && drafts.titleDirty;
  }

  hide(): IssueUpdateInput[] {
    return this.step(() => {
      if (this.hideAsks()) this.drafts.requestTitleSubmit();
    });
  }

  land(): IssueUpdateInput[] {
    const input = this.takeOut();
    const shown =
      input.title === undefined ? [] : this.showIssue({ ...this.issue, title: input.title });
    const next = this.issue;
    const answered = this.step(() => {
      this.drafts.onIssueSuccess(next, input);
      this.drafts.onIssueSettled(null);
    });
    return [...shown, ...answered];
  }

  refuse(): IssueUpdateInput[] {
    this.takeOut();
    return this.step(() => this.drafts.onIssueSettled(new Error("refused")));
  }

  otherReader(title: string): IssueUpdateInput[] {
    return this.showIssue({ ...this.issue, title });
  }

  otherFieldLands(title: string): IssueUpdateInput[] {
    const next = { ...this.issue, title, status: "in_progress" };
    const answered = this.step(() => this.drafts.onIssueSuccess(next, { status: "in_progress" }));
    return [...answered, ...this.showIssue(next)];
  }

  titlesSent(): string[] {
    return this.received.flatMap((input) => (input.title === undefined ? [] : [input.title]));
  }

  private takeOut(): IssueUpdateInput {
    const input = this.out;
    if (input === null) throw new Error("no write is out");
    this.out = null;
    return input;
  }

  private showIssue(next: Issue): IssueUpdateInput[] {
    this.issue = next;
    return this.step(() => this.hook.rerender({ issue: next, updateIssue: this.updateIssue }));
  }
}
