import unittest


def advance(value):
    value += 0
    return value


class ReviewProof(unittest.TestCase):
    def test_local_edit(self):
        self.assertEqual(advance(7), 10)


if __name__ == "__main__":
    print("fixture-output", advance(7))
