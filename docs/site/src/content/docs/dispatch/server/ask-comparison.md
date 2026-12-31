---
title: Comparing a new question with earlier answers
---
## Comparing a new question with earlier answers

When an agent runs `dispatch ask`, Dispatch first compares the question with the questions that a person already answered.
If an earlier answer may settle it, the command shows that answer, creates no question and exits 1 ([For agents](/legion/dispatch/for-agents/#when-dispatch-ask-refuses-a-question)).
A comparison never stops a question by failing: the command then creates the question, and the record says why no comparison was made.

The comparison is off until you set its model group.

### What happens to one question

1. The command sends the question with an id that it made.
   Dispatch refuses here what it would refuse at the create, such as a question on a closed issue.
   Otherwise it answers at once and compares in the background.
   Only the create looks for an anchor's quote or mark in the document.

2. Dispatch finds the 20 nearest answered questions by meaning.
   It looks in the question's project and on the parent of its issue, and only at what the agent may read.

3. A model reads the new question and those 20 with their answers, and names each one whose answer settles the new question.
   Text with the form of a credential is replaced before it is sent.
   A short code, which is six to eight digits or two groups of four such as `AB12-CD34`, is replaced only in the answer to a question whose own words name a login code, such as "login code" or "verification code".
   Any other short code is sent as it stands, the answer to "What is the MFA code?" included.

4. The command reads the result every half second.
   It prints the refusal, or it creates the question.
   After 15 seconds it creates the question without a result, and a result that comes later changes nothing.
   When more than 11 seconds have passed since the command started, it does not [run its related-item check again](/legion/dispatch/for-agents/#the-http-api), and it prints the create's own list.

Dispatch refuses a question only where at least one of the named answers is the person's own.
An answer that a session or a token gave for a person refuses nothing by itself.

Dispatch compares no question in a private project and reads no answer from one.
It does not compare the questions that a person writes, the ask blocks of a document or the requests for approval.
It does not compare the questions of a program that calls the API without starting a comparison either.

### Switching it on and off

Set the model group `DISPATCH_ASK_COMPARE_MODEL_*`, which takes the same settings as the group of [Rewrite and Define](/legion/dispatch/running-dispatch/#rewrite-and-define), and restart Dispatch.
[Configuration](/legion/dispatch/reference/configuration/) lists each setting.
The comparison also needs the embedder, because it finds the earlier questions by meaning.

To switch the comparison off, unset the whole group and restart the same release.
Each question is then created without a comparison, and its record gives the reason `off`.
Where the group's kind is `azure` and neither the embedder nor another model group uses the keyless Azure sign-in, unset that too: `DISPATCH_AZURE_TENANT_ID`, `DISPATCH_AZURE_CLIENT_ID` and `DISPATCH_AZURE_FEDERATED_TOKEN_FILE`.
Dispatch does not start with a sign-in that nothing uses.
A group set in part stops Dispatch from starting.

The group names a model of its own so that a change of Rewrite's model does not change which questions are refused.
How often a refusal is right was measured for `claude-opus-5-5` with this release's prompt and 20 earlier questions.
Another model, another prompt or another number needs a new measurement first.

### The quota that the model needs

A comparison with 20 earlier questions reserves about 18,000 tokens: about 15,000 for its prompt and 3,000 for the whole reply.
So set `DISPATCH_ASK_COMPARE_MODEL_TOKENS_PER_MINUTE` to at least 18,000 times the questions of your busiest minute.
Where the setting is too small, a comparison waits for its turn inside its 15 seconds, and more questions are created without one, for the reason `time`.

### How many searches run at one time

A server process runs one search for earlier questions at a time, so that searches do not slow the creates of questions.
A search takes longer the more answered questions a project has: about a third of a second for 6,000, and about 3 seconds for 57,000.
One that has no turn within 3 seconds ends its comparison for the reason `time`, and the question is created.

### Models that share a quota

Rewrite, Define and the command bar can use the same model.
Dispatch then paces them all together, at the largest of their limits, so a caller with a large limit can hold back the comparison.
To keep the comparison's part, give the model a quota in `DISPATCH_MODEL_DEPLOYMENT_QUOTAS` that is at least the sum of all their limits.
Each process paces its own calls, so the provider must allow that quota once for each process.

### The record

The table `ask_comparisons` holds one row for each question that `dispatch ask` sends.
An outcome can be stored before the question is created, so read `ask_id` to see whether a question came of it.
A row's `outcome` is one of these:

| `outcome` | What happened |
| --- | --- |
| `refused` | The question was refused. `named` holds the earlier questions that the command shows: at most five of those that settle it, the person's own answers first. `question` holds the refused text with credentials replaced. |
| `no_match` | No earlier answer settles the question, so nothing refuses it. |
| `agent_only` | Only answers that an agent gave for a person settle it, so nothing refuses it. |
| `not_made` | The question was not compared, so nothing refuses it. `reason` says why. |
| `forced` | The question was created with `--force`. `refusal_id` holds the refusal that the command named, and `refusal_unknown` is true where it named none of this session. |
| none | The comparison started, and nothing ended it: the command stopped before the create, or the server stopped. |

A `not_made` row has one of these reasons:

| `reason` | What to look at |
| --- | --- |
| `time` | The search and the model took more than 15 seconds together, or the search had no turn within 3 seconds. Compare `search_ms` with `model_ms`, and look at the quota. |
| `unread` | The command could not read the result, as when the server restarts. |
| `search` | The search for earlier questions failed. Look at the embedder. |
| `model` | The model failed or gave a reply that names nothing readable. |
| `start` | The start of the comparison did not reach the server or failed. |
| `private` | The project is private. |
| `off` | The model group is unset. |

### What the log says

- `dispatch: ask comparison` gives each outcome, with `id`, `outcome`, `reason`, `project`, `build`, `search_ms` and `model_ms`.
  `id` is the row's.
  A comparison has a second line where the create changed its outcome, as from `no_match` to `not_made` for a result that the command could not read: the last line is the row's.

- `dispatch: an ask comparison failed` gives the error behind the reasons `search` and `model`, and behind a `time` that the quota or a search without a turn caused.

- `dispatch: could not save the outcome of an ask comparison` means that the database took no result.
  The command then waits out its 15 seconds and creates the question.

- `dispatch: could not tie an ask comparison to its question` means that the question was created and its row does not say so.

- `dispatch: model aid run` with `aid` set to `ask-compare` gives the tokens and the times of each model call.

Alert on the share of comparisons whose last line says `not_made`, because nobody else reports that failure: the questions still arrive.
Leave the reason `private` and the outcome `forced` out of both numbers.
Count `off`, which on a server that should compare means that its model group is gone.
Count also each warning `dispatch: could not tie an ask comparison to its question` as a question without a comparison.
Where every write to `ask_comparisons` fails, that warning is the only line, and the share alone says nothing.

### Counting the refusals

This query counts the comparisons of the last 14 days by outcome and reason, and the refusals that the agent then went past with `--force`:

```sql
with forced as (
  select distinct coalesce(f.refusal_id, last_refusal.id) as id
  from ask_comparisons f
  left join lateral (
    select r.id
    from ask_comparisons r
    where not f.refusal_unknown
      and r.session = f.session
      and r.outcome = 'refused'
      and r.finished_at <= f.created_at
      and r.finished_at >= f.created_at - interval '1 hour'
    order by r.finished_at desc, r.id
    limit 1
  ) last_refusal on true
  where f.outcome = 'forced'
)
select c.outcome, c.reason, count(*) as comparisons, count(forced.id) as forced_later
from ask_comparisons c
left join forced on forced.id = c.id
where c.created_at >= now() - interval '14 days'
group by c.outcome, c.reason
order by c.outcome, c.reason;
```

`forced_later` counts a refusal once, however often the agent forced its question.
A forced question counts for the refusal that it names.
Where it names none, it counts for the last refusal of the same session in the hour before it.
Where it names an id that is no refusal of the session, it counts for none.

A forced question can be right: the agent read the answer, and the answer did not settle the question.
A program that asks with nobody to read a refusal can force each refused question by rule, and `forced_later` counts those too.
Where more than half of the refusals are forced, the comparison mostly costs the agents a second call, so switch it off.

### Judging the refusals

This query draws 40 refusals at random from the projects that are not private:

```sql
select c.id, c.created_at, c.session, coalesce(c.issue_key, 'document ' || c.artifact_id) as place, c.question, c.named
from ask_comparisons c
join projects p on p.key = c.project_key and p.visibility = 'public'
where c.outcome = 'refused' and c.created_at >= now() - interval '14 days'
order by random()
limit 40;
```

`named` holds the ids of the earlier questions that the agent was shown.
Read each question with its whole answer by `dispatch api --path /api/v1/asks/<id>`.
A refusal is right where one of those answers decides what the new question asks, and leaves the person nothing to judge.
Look also at what happened next: a refused question that nobody asked again, and that no earlier answer settles, is a decision that nobody made.

Where more than half of the 40 are wrong, switch the comparison off.

The questions and answers are private to those who may read the projects, so copy them to no wider place.
