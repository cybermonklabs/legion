-- 20261206142832_held_output_lines.up.sql — the output parent's durable queue of lines waiting
-- for the child's next successful project privacy read.
--
-- seq orders the drain across restarts. held_at records the database's time when the parent
-- appends the line. line is bytea, not text: the gate must retain every original byte, including
-- NUL, invalid UTF-8 and a final line with no newline. The parent commits each append before it
-- reads another line and deletes a row only after writing the form the next privacy read decides.
-- It reserves a sequence before the INSERT and keeps it through every retry. An INSERT whose
-- reply was lost can already have committed, so each attempt names that same sequence and uses
-- ON CONFLICT DO NOTHING; neither the committed line count nor its byte count grows twice.
-- Each drain read retires the line the gate wrote last in the statement that reads the next
-- line. A sequence decided before its append's outcome was known is first fenced by a separate
-- INSERT ON CONFLICT DO NOTHING, so an unfinished original INSERT ends before the retire takes
-- its snapshot. The parent keeps both IDs until retirement succeeds. A crash between an output
-- write and that next read leaves one emitted committed line for the next process to write again.
-- Only the child's normal Migrate creates this table, after its project hold. The parent's lazy
-- pool runs no migration and returns every table or connection error to the gate for retry.
--
-- The way back leaves the table, its sequence, every held line and this migration's version row
-- in place. The earlier release names none of them in any statement, so no SQL is needed at the
-- rollback. A roll forward finds the version recorded and drains the kept lines only after the
-- next child's first successful privacy read. Dropping the table or deleting its version row
-- would lose held output or make the next Migrate fail at a table already present
-- (docs/rollbacks/20261206142832_held_output_lines.md).
create table held_output_lines (
  seq bigserial primary key,
  held_at timestamptz not null,
  line bytea not null
);
