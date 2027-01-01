-- packages/envoy/internal/cipher/store/migrations/0049_person_standing.up.sql
-- replaces: 0049_person_standing.up.sql sha256:3a3f3fc2c531ac6f13988d8c93f0efe812a5d4c458da073ca4abc81659b860ea
-- The last answer Dispatch gave the broker for each person, whether Dispatch holds
-- them, so an outage of Dispatch releases no held person and a restart or a second process
-- answers alike. Each answer is written unless the row holds a later one, by Dispatch's own clock
-- (the answer's as_of). person is a login as record.CanonicalLogin spells it.
--
-- A not-held answer can carry a deadline (not_held_until). The broker keeps it with the answer,
-- written under the same answered_at rule, so a kept not-held answer serves until its deadline and
-- not at it, at a restart and at a second broker process as at the first. Null for a held answer
-- and for a not-held answer with none; Dispatch's person route leaves not_held_until unset.
create table person_standing (
  person text primary key check (person <> '' and person = btrim(person) and person !~ '[A-Z]'),
  held boolean not null,
  answered_at timestamptz not null,
  not_held_until timestamptz
);
