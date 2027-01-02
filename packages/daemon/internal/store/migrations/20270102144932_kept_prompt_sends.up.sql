-- The daemon keeps the decisions in each typed architect prompt before it sends the prompt.
-- The send identity, session and tree outlive the pending delivery. A receipt clears the JSON
-- in the transaction that records who was told. The send identity prevents a repeated save
-- from restoring the payload or replacing it with another one.
--
-- It carries no way back: a release before this one does not use the table, and keeping it
-- through rollback preserves prompts whose receipts have yet to arrive.
create table kept_prompt_sends (
  claim_token text not null,
  generation bigint not null check (generation > 0),
  send_id text not null,
  tree text not null,
  session text not null,
  kept jsonb check (jsonb_typeof(kept) = 'object'),
  first_send boolean not null,
  primary key (claim_token, generation, send_id)
);
