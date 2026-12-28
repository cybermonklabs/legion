def consume_move(moved, source, destination):
    previous = moved.get(source)
    if previous is None:
        moved[source] = destination
    return previous
# A changed checker, for the control of INFRA-6469.
