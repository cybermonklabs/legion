-- Replace <PROJECT> with the project key, with its daemon stopped.
begin;

delete from outbox where kind = 'stacked_carry_read' and project = '<PROJECT>';

commit;
