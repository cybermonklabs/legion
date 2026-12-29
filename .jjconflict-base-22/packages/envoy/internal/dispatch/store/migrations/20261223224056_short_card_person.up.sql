-- Old cards expire without replacement. New cards record the person for slot coordination.
alter table going_requests add column card_person text;
