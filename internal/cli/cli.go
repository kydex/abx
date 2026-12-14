// Package cli parses arguments without reading host state.
package cli

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/kydex/abx/internal/profile"
)

type Kind string

const (
	Run           Kind = "run"
	Shell         Kind = "shell"
	Work          Kind = "work"
	Inspect       Kind = "inspect"
	Verify        Kind = "verify"
	Help          Kind = "help"
	Version       Kind = "version"
	ProfileCreate Kind = "profile create"
	ProfileShow   Kind = "profile show"
	ProfileList   Kind = "profile list"
)

type Command struct {
	Kind    Kind
	Profile string
	Args    []string
}

const Usage = `abx:
  abx profile create <profile>
  abx profile show <profile>
  abx profile list
  abx run <profile> [-- <argument>...]
  abx shell <profile>
  abx work <profile>
  abx inspect <profile>
  abx verify <profile>
  abx help | -h | --help
  abx version | -v | --version
No arguments: same as "abx help"; after run, a bare -- adds no run arguments.
Options are recognized only as the first argument; elsewhere they are argument
errors, and run arguments for the agent follow --.
Storage: $XDG_DATA_HOME/abx (used only when absolute), or .local/share/abx in the passwd home.`

func Parse(args []string) (Command, error) {
	if len(args) == 0 {
		return Command{Kind: Help}, nil
	}
	k := Kind(args[0])
	// Help and version are recognised only where the command itself goes.
	// Scanning later positions made "profile create demo --version" print the
	// version, exit 0 and create nothing: a silent no-op that reads as success.
	// Subcommands keep their documented "no extra arguments" refusal instead.
	switch k {
	case "-h", "--help":
		k = Help
	case "-v", "--version":
		k = Version
	}
	switch k {
	case "profile":
		if len(args) < 2 {
			return Command{}, errors.New("profile requires create, show or list")
		}
		// An option-like token is a mistyped flag wherever a subcommand or a
		// name can go, not only in the name positions inside the subcommands.
		// The bare dashes are not options at all: here they name the missing
		// subcommand.
		if strings.HasPrefix(args[1], "-") {
			if args[1] == "-" || args[1] == "--" {
				return Command{}, fmt.Errorf(
					"profile requires create, show or list; %s is not one", quoteToken(args[1]))
			}
			return Command{}, namePositionError(args[1], k)
		}
		k = Kind("profile " + args[1])
		switch k {
		case ProfileList:
			if len(args) != 2 {
				return Command{}, errors.New("profile list takes no arguments; run \"abx --help\"")
			}
			return Command{Kind: k}, nil
		case ProfileCreate, ProfileShow:
			if len(args) != 3 {
				return Command{}, fmt.Errorf("%s requires exactly one name; run \"abx --help\"", k)
			}
			if strings.HasPrefix(args[2], "-") {
				return Command{}, namePositionError(args[2], k)
			}
			if err := profile.ValidateName(args[2]); err != nil {
				return Command{}, err
			}
			return Command{Kind: k, Profile: args[2]}, nil
		default:
			return Command{}, fmt.Errorf("unknown profile command %s; run \"abx --help\"", quoteToken(args[1]))
		}
	case Help, Version:
		if len(args) != 1 {
			return Command{}, fmt.Errorf("%s takes no arguments; run \"abx --help\"", args[0])
		}
		return Command{Kind: k}, nil
	case Run, Shell, Work, Inspect, Verify:
		if len(args) < 2 {
			return Command{}, fmt.Errorf("%s requires a profile", k)
		}
		// A leading hyphen is a mistyped flag, not a name: say so and point
		// at the help, instead of reciting the profile name rules.
		if strings.HasPrefix(args[1], "-") {
			return Command{}, namePositionError(args[1], k)
		}
		if err := profile.ValidateName(args[1]); err != nil {
			return Command{}, err
		}
		c := Command{Kind: k, Profile: args[1]}
		if len(args) > 2 {
			if k == Run && args[2] != "--" {
				return Command{}, fmt.Errorf("run arguments must follow --: " +
					"abx run <profile> -- <argument> [additional arguments]")
			}
			if k != Run {
				return Command{}, fmt.Errorf("unexpected arguments to %s; run \"abx --help\"", k)
			}
			c.Args = slices.Clone(args[3:])
		}
		return c, nil
	default:
		return Command{}, fmt.Errorf("unknown command %s; run \"abx --help\"", quoteToken(args[0]))
	}
}

const maxQuotedTokenBytes = 128

// quoteToken bounds a user-supplied argument in a diagnostic. Profile names
// are capped at 64 bytes by the name domain; command and option tokens did not
// have a bound, so a 100 KiB argument reached stderr almost unchanged.
func quoteToken(arg string) string {
	if len(arg) <= maxQuotedTokenBytes {
		return fmt.Sprintf("%q", arg)
	}
	return fmt.Sprintf("%q (%d bytes)", arg[:maxQuotedTokenBytes], len(arg))
}

// namePositionError explains a token in a name position that cannot be a
// name: a bare "-" or "--" is not an option at all, and any other
// option-like token is a mistyped flag, so both point at the help instead of
// the name rules.
func namePositionError(arg string, k Kind) error {
	if arg == "-" || arg == "--" {
		return fmt.Errorf("%s requires a profile name; %s is not one", k, quoteToken(arg))
	}
	return fmt.Errorf("unknown option %s for %s; run \"abx --help\"", quoteToken(arg), k)
}
