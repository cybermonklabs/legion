---
title: Comparing a new question with earlier answers
---
## Comparing a new question with earlier answers

When an agent runs `dispatch ask`, Dispatch first compares the question with the questions that a person already answered.
If an earlier answer may settle it, the command shows that answer, creates no question and exits 1 ([For agents](/legion/dispatch/for-agents/#when-dispatch-ask-refuses-a-question)).
A comparison never stops a question by failing: the command then creates the question, and the record says why no comparison was made.

The comparison is off until you set its model group.

### What happens to one question

1. The command sends the question to the route that creates it, with `dry_run=true` in the query and with an id that it made.
   Dispatch creates nothing, and its answer is the result of the comparison.
   It refuses what it would refuse at the create, such as a question on a closed issue.
   Only the create looks for an anchor's quote or mark in the document.

2. Dispatch finds the 20 nearest answered questions by meaning.
   It looks in the question's project and on the parent of its issue, and only at what the agent may read.

3. A model reads the new question and those 20 with their answers, and names each one whose answer settles the new question.
   Text with the form of a credential is replaced before it is sent.
   A short code, which is six to eight digits or two groups of four such as `AB12-CD34`, is replaced only in the answer to a question whose own words name a login code, such as "login code" or "verification code".
   Any other short code is sent as it stands, the answer to "What is the MFA code?" included.

4. Dispatch reads the named questions again, since the model can take seconds.
   One that is open again, or that the agent may no longer read, settles nothing.
   When the agent's credential has ended, or the agent may no longer read the issue or the document that the new question is for, Dispatch answers as it answers the creation of that question, and writes no record.
   Otherwise it writes the record and answers.

5. The command prints the refusal, or it creates the question.
   Dispatch ends each comparison 15 seconds after it arrived.
   A command that hears nothing for 15.5 seconds creates the question without a result, and a result that comes later changes nothing.
   When more than 11 seconds have passed since the command started, it does not [run its related-item check again](/legion/dispatch/for-agents/#the-http-api), and it prints the create's own list.

Dispatch refuses a question only where at least one of the named answers is the person's own.
An answer that a session or a token gave for a person refuses nothing by itself.
Where the question's row and its node in the graph disagree on an answer, Dispatch cannot tell who gave it, and leaves that question out.

Dispatch compares no question in a private project and reads no answer from one.
It does not compare the ask blocks of a document or the requests for approval.
It compares no question that is created without a dry run, such as one that a person writes in the web app or one of a program that only calls the create.

### Switching it on and off

Set the model group `DISPATCH_ASK_COMPARE_MODEL_*`, which takes the same settings as the group of [Rewrite and Define](/legion/dispatch/running-dispatch/#rewrite-and-define), and restart Dispatch.
[Configuration](/legion/dispatch/reference/configuration/) lists each setting.
The comparison also needs the embedder, because it finds the earlier questions by meaning.

To switch the comparison off, unset the whole group and restart the same release.
Each question is then created without a comparison, and its record gives the reason `off`.
Where the group's kind is `azure` and neither the embedder, the reranker nor another model group uses the keyless Azure sign-in, unset that too: `DISPATCH_AZURE_TENANT_ID`, `DISPATCH_AZURE_CLIENT_ID` and `DISPATCH_AZURE_FEDERATED_TOKEN_FILE`.
Dispatch does not start with a sign-in that nothing uses.
A group set in part stops Dispatch from starting.

The group names a model of its own so that a change of Rewrite's model does not change which questions are refused.
How often a refusal is right was measured for `claude-opus-5-5` with this release's prompt and 20 earlier questions.
Another model, another prompt or another number needs a new measurement first.

### The quota that the model needs

A comparison with 20 earlier questions reserves about 18,000 tokens: about 15,000 for its prompt and 3,000 for the whole reply.
So set `DISPATCH_ASK_COMPARE_MODEL_TOKENS_PER_MINUTE` to at least 18,000 times the questions of your busiest minute.
Where the setting is too small, a comparison can wait for its turn inside its 15 seconds.
Where its turn cannot come in time, or where it needs more tokens than one whole minute allows, it ends at once for the reason `time`, with no call to the model.
The question is then created without a comparison.

### How many comparisons run at one time

A server process holds at most 32 comparisons at one time.
One more ends at once for the reason `time`, and the question is created.

Of these, two at a time search for earlier questions, so that searches do not slow the creates of questions.
In a project with 57,000 answered questions, a search along the index takes about a quarter of a second, and one that compares the new question with each of them 4 seconds or more ([How the search reads](#how-the-search-reads)).
A search that has no turn within 3 seconds ends its comparison for the reason `time`, so slow ones can cost those behind them their comparison.

### How the search reads

The search reads the vectors of the project's own questions from `meaning_vectors`, which the search of Dispatch also reads, whatever `DISPATCH_MEANING_VECTOR_ARMS` says.
In a project with many questions it walks their index, so its time hardly grows with their number.
It keeps the 400 pieces of text nearest to each vector of the new question, so it can miss an earlier question that a comparison with each of them finds.

Where it cannot do so, it compares the new question with every answered question of the project, which takes longer the more there are.
`search_read` names which of the two it did, in the log and in `detail`:

| `search_read` | How the search read |
| --- | --- |
| `index` | Along the project's own index. |
| `small` | With every answered question, because the project has so few that a walk would not be quicker. |
| `fill_not_done` | With every answered question, because `meaning_vectors` is not filled yet. |
| `fill_unread` | The same, because Dispatch could not read whether it is filled. |
| `graph_cold` | The same, because the index was not in memory and a walk took over a second. |
| `graph_missing` | The same, because the index is not built yet, or the project's vectors were being moved, as after a change of its visibility. |
| `graph_held` | The same, because a rebuild put a new index in the place of the one being walked. |
| `walk_short` | The same, because the walk ended with fewer than 400 pieces of text and had missed some. |
| `reach_failed` | The same, because Dispatch could not read the state of the indexes. |

Dispatch restarts with no index in memory after its database does, and reads them in again by itself.
A search that fails or runs out of time has the word of the way that it was going, and none where it ended before that was known.
A share of other words than `index` and `small` that stays means that the searches are slow in a large project: look at the fill and the indexes.

### Models that share a quota

Rewrite, Define and the command bar can use the same model.
Dispatch then paces them all together, at the largest of their limits, so a caller with a large limit can hold back the comparison.
To keep the comparison's part, give the model a quota in `DISPATCH_MODEL_DEPLOYMENT_QUOTAS` that is at least the sum of all their limits.
Each process paces its own calls, so the provider must allow that quota once for each process.

### The record

The table `near_copy_checks` holds one row for each question that `dispatch ask` sends, with `kind` set to `ask`.
Its rows with `kind` set to `issue` are of the check of new issues for near copies, and both use the same words for `outcome`.
Both routes that read near-copy checks show the rows of issues alone.
What only a question has is in the column `detail`, a JSON object.

An outcome is stored before the question is created, so read `detail ->> 'ask'` to see whether a question came of it.
A row's `outcome` is one of these:

| `outcome` | What happened |
| --- | --- |
| `refused` | The question was refused. `named` in `detail` holds the ids of the earlier questions that the command shows: at most five of those that settle it, the person's own answers first. `question` holds the refused text with credentials replaced. |
| `passed` | Nothing refuses the question. Where `by_agent` in `detail` is true, answers that an agent gave for a person settle it, and no answer of a person's own does. |
| `not_made` | The question was not compared, so nothing refuses it. `reason` says why. |
| `forced` | The question was created with `--force`. `refusal` in `detail` holds the refusal that the command named, and `refusal_unknown` is true where it named none of the same writer for the same issue or document. |

A `not_made` row has one of these reasons:

| `reason` | What to look at |
| --- | --- |
| `time` | The comparison took 15 seconds, the model took 14 seconds, the search had no turn within 3 seconds, the quota had no room for the model's call in time, or the process held 32 comparisons. Compare `embed_ms`, `search_ms` and `model_ms` in `detail`, and look at the quota. |
| `unread` | The command heard no result, as when the server restarts. |
| `search` | The search for earlier questions failed, or, after the model, the second check of what the asker may see or the second read of the earlier questions did. Look at the embedder and the database. |
| `model` | The model failed or gave a reply that names nothing readable. |
| `private` | The project is private. |
| `off` | The model group is unset. |
| `unrecorded` | The comparison ended, and its row could not be written. Such a comparison refuses nothing. A create that names a comparison of another writer, or of another issue or document, also gets a row of its own with this reason. |

### What the log says

- `dispatch: ask comparison` gives each outcome, with `id`, `outcome`, `reason`, `project` and `build`, and with the milliseconds of each step that began: `embed_ms` for the embedder, `search_ms` for the wait for a turn and the search, `model_ms` for the model.
  `search_read` says how the search read ([How the search reads](#how-the-search-reads)).
  `id` is the row's.
  A comparison has a second line where the create changed its outcome, as from `passed` to `not_made` for a result that the command did not hear: the last line is the row's.

- `dispatch: request` is the access log's line of each call.
  That of a comparison has `dry_run` set to true, the same three times and `search_read`, also where the command left or the server stopped.
  What is left of `elapsed_ms` is Dispatch's own work.

- `dispatch: an ask comparison failed` gives the error behind the reasons `search` and `model`, and behind a `time` that the quota or a search without a turn caused.

- `dispatch: could not write the row of an ask comparison` means that the database took no row.
  The comparison then refuses nothing.

- `dispatch: could not tie an ask comparison to its question` means that the question was created and its row does not say so.

- `dispatch: model aid run` with `aid` set to `ask-compare` gives the tokens and the times of each model call.

The metric of request times counts a comparison apart from the creates, under the route's name with `?dry_run=true`.

Alert on the share of comparisons whose last line says `not_made`, because nobody else reports that failure: the questions still arrive.
Leave the reason `private` and the outcome `forced` out of both numbers.
Count `off`, which on a server that should compare means that its model group is gone.
Count also each warning `dispatch: could not tie an ask comparison to its question` as a question without a comparison.
Where every write to `near_copy_checks` fails, that warning is the only line of a create, and the share alone says nothing.

### Counting the refusals

This query counts the comparisons of the last 14 days by outcome and reason, and the refusals that the agent then went past with `--force`:

```sql
with forced as (
  select distinct coalesce((f.detail ->> 'refusal')::uuid, last_refusal.id) as id
  from near_copy_checks f
  left join lateral (
    select r.id
    from near_copy_checks r
    where not f.detail ? 'refusal_unknown'
      and r.kind = 'ask'
      and r.actor_kind = f.actor_kind
      and r.actor_id = f.actor_id
      and r.outcome = 'refused'
      and r.created_at <= f.created_at
      and r.created_at >= f.created_at - interval '1 hour'
    order by r.created_at desc, r.id
    limit 1
  ) last_refusal on true
  where f.kind = 'ask' and f.outcome = 'forced'
)
select c.outcome, c.reason, count(*) as comparisons, count(forced.id) as forced_later
from near_copy_checks c
left join forced on forced.id = c.id
where c.kind = 'ask' and c.created_at >= now() - interval '14 days'
group by c.outcome, c.reason
order by c.outcome, c.reason;
```

`forced_later` counts a refusal once, however often the agent forced its question.
A forced question counts for the refusal that it names.
Where it names none, it counts for the last refusal of the same writer in the hour before it.
Where it names an id that is no refusal of that writer for the same issue or document, it counts for none.

A forced question can be right: the agent read the answer, and the answer did not settle the question.
A program that asks with nobody to read a refusal can force each refused question by rule, and `forced_later` counts those too.
Where more than half of the refusals are forced, the comparison mostly costs the agents a second call, so switch it off.

### Judging the refusals

This query draws 40 refusals at random from the projects that are not private:

```sql
select c.id, c.created_at, c.actor_id, coalesce(c.issue_key, 'document ' || (c.detail ->> 'artifact')) as place,
  c.detail ->> 'question' as question, c.detail -> 'named' as named
from near_copy_checks c
join projects p on p.key = c.project_key and p.visibility = 'public'
where c.kind = 'ask' and c.outcome = 'refused' and c.created_at >= now() - interval '14 days'
order by random()
limit 40;
```

`named` holds the ids of the earlier questions that the agent was shown.
Read each question with its whole answer by `dispatch api --path /api/v1/asks/<id>`.
A refusal is right where one of those answers decides what the new question asks, and leaves the person nothing to judge.
Look also at what happened next: a refused question that nobody asked again, and that no earlier answer settles, is a decision that nobody made.

Where more than half of the 40 are wrong, switch the comparison off.

The questions and answers are private to those who may read the projects, so copy them to no wider place.
