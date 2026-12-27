"""Command-line entry point for instruction analysis."""

import argparse
import importlib
import importlib.util

COMMANDS = {
    'diagnose': ('report', 'Diagnose corrected failures in a window'),
    'weekly': ('weekly', 'Review a week with a frozen codebook'),
    'scorer': ('scorer', 'Build and validate an action scorer'),
    'rerun': ('rerun', 'Compare actions after changing an instruction'),
    'clarity': ('clarity_measure', 'Validate a density measure of unexplained references'),
    'pairwise': ('pairwise_measure', 'Prepare and check blind answer pairs'),
    'claims': ('claims', 'Check agent claims against tool output'),
    'export': ('export', 'Write a weekly packet for the review page'),
    'ledger': ('ledger', 'Reconstruct which instructions were loaded at each turn'),
    'screens': ('screens', 'Rank instruction passages using discovery episodes'),
    'review-unseen': ('review_unseen', 'Review a frozen session sample for contradicted claims'),
}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest='command', required=True)
    handlers = {}
    for name, (module, description) in COMMANDS.items():
        command = commands.add_parser(name, help=description, description=description)
        if importlib.util.find_spec(module) is not None:
            implementation = importlib.import_module(module)
            implementation.configure(command)
            handlers[name] = implementation.run
    args = parser.parse_args(argv)
    if args.command not in handlers:
        parser.error(f'{args.command} is not available in this checkout')
    return handlers[args.command](args)


if __name__ == '__main__':
    raise SystemExit(main())
