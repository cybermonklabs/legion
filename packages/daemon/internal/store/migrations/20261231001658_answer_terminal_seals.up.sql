-- The default refuses historical questions whose earlier invocation and callback admission
-- history may be missing. Only the first receive in an evidence-aware daemon enrolls a question.
alter table answer_questions add column writer_evidence_enrolled boolean not null default false;
alter table answer_questions add column writer_terminal_subject text;
alter table answer_questions add constraint answer_questions_sealed_terminal
    check (writer_terminal_subject is null or (writer_evidence_enrolled and state in ('dropped', 'passed_on')));
