package cli

import "strings"

// Parse recognizes exactly the public list and run subcommands.
func Parse(argv []string) (Result, error) {
	if len(argv) == 1 && (argv[0] == "-h" || argv[0] == "--help") {
		return Help{page: RootHelpPage}, nil
	}
	if len(argv) == 1 && argv[0] == "--version" {
		return Version{}, nil
	}
	if len(argv) == 0 {
		return nil, usageErrorf("a subcommand is required (list or run)")
	}
	switch argv[0] {
	case "list":
		return parseList(argv[1:])
	case "run":
		return parseRun(argv[1:])
	default:
		return nil, usageErrorf("unknown subcommand %s (expected list or run)", argv[0])
	}
}

func parseList(argv []string) (Result, error) {
	var options listOptions
	for index := 0; index < len(argv); index++ {
		name := argv[index]
		switch name {
		case "-h", "--help":
			return Help{page: ListHelpPage}, nil
		case "--all":
			if options.all {
				return nil, duplicateOption(name)
			}
			options.all = true
		case "--probe":
			if options.probe {
				return nil, duplicateOption(name)
			}
			options.probe = true
		case "--measure":
			if options.measure {
				return nil, duplicateOption(name)
			}
			options.measure = true
		case "--network":
			value, next, err := optionValue(argv, index, name)
			if err != nil {
				return nil, err
			}
			options.networks, index = append(options.networks, value), next
		case "--probe-url":
			value, next, err := optionValue(argv, index, name)
			if err != nil {
				return nil, err
			}
			if options.probeURLSet {
				return nil, duplicateOption(name)
			}
			options.probeURL, options.probeURLSet, index = value, true, next
		case "--measure-url":
			value, next, err := optionValue(argv, index, name)
			if err != nil {
				return nil, err
			}
			if options.measureURLSet {
				return nil, duplicateOption(name)
			}
			options.measureURL, options.measureURLSet, index = value, true, next
		case "--measure-duration":
			value, next, err := optionValue(argv, index, name)
			if err != nil {
				return nil, err
			}
			if options.durationSet {
				return nil, duplicateOption(name)
			}
			options.duration, options.durationSet, index = value, true, next
		default:
			return nil, usageErrorf("unknown list option %s", name)
		}
	}
	return buildList(options)
}

func parseRun(argv []string) (Result, error) {
	optionArgs, child, help, err := splitRunCommand(argv)
	if err != nil {
		return nil, err
	}
	if help {
		return Help{page: RunHelpPage}, nil
	}
	options := runOptions{argv: child}
	seen := make(map[string]bool)
	for len(optionArgs) > 0 {
		name := optionArgs[0]
		if seen[name] && name != "--network" && name != "--dns" {
			return nil, duplicateOption(name)
		}
		seen[name] = true
		arity, _ := runOptionArity(name)
		if arity == 0 {
			options.setFlag(name)
		} else if err := options.setValue(name, optionArgs[1]); err != nil {
			return nil, err
		}
		optionArgs = optionArgs[1+arity:]
	}
	return buildRun(options)
}

func (options *runOptions) setFlag(name string) {
	switch name {
	case "--auto-weight":
		options.auto = true
	case "--no-tui":
		options.noTUI = true
	case "--mouse":
		options.mouse = true
	case "--follow-symlinks":
		options.followSymlinks = true
	}
}

func (options *runOptions) setValue(name, value string) error {
	switch name {
	case "--files-from":
		return options.setFilesFrom(value)
	case "--source":
		options.source, options.sourceSet = strings.TrimRight(value, "/"), true
	case "--network":
		options.networks = append(options.networks, value)
	case "--measure-url":
		options.measureURL, options.measureURLSet = value, true
	case "--measure-duration":
		options.duration, options.durationSet = value, true
	case "--dns":
		options.dns = append(options.dns, value)
	case "--log-dir":
		options.logDir, options.logDirSet = value, true
	}
	return nil
}

func (options *runOptions) setFilesFrom(path string) error {
	if path == "" || strings.IndexByte(path, 0) >= 0 {
		return usageErrorf("--files-from requires a nonempty path without NUL")
	}
	options.filesFrom = path
	return nil
}

func splitRunCommand(argv []string) ([]string, []string, bool, error) {
	for index := 0; index < len(argv); {
		argument := argv[index]
		if argument == "--" {
			return cloneArgs(argv[:index]), cloneArgs(argv[index+1:]), false, nil
		}
		if !strings.HasPrefix(argument, "-") {
			return cloneArgs(argv[:index]), cloneArgs(argv[index:]), false, nil
		}
		if argument == "-h" || argument == "--help" {
			return nil, nil, true, nil
		}
		arity, known := runOptionArity(argument)
		if !known {
			return nil, nil, false, usageErrorf("unknown run option %s", argument)
		}
		if arity == 1 && (index+1 >= len(argv) || argv[index+1] == "--") {
			return nil, nil, false, usageErrorf("option %s requires a value", argument)
		}
		index += arity + 1
	}
	return cloneArgs(argv), nil, false, nil
}

func runOptionArity(name string) (int, bool) {
	switch name {
	case "--auto-weight", "--no-tui", "--mouse", "--follow-symlinks":
		return 0, true
	case "--files-from", "--source", "--network", "--measure-url", "--measure-duration", "--dns", "--log-dir":
		return 1, true
	default:
		return 0, false
	}
}

func optionValue(argv []string, index int, name string) (string, int, error) {
	if index+1 >= len(argv) || argv[index+1] == "--" {
		return "", index, usageErrorf("option %s requires a value", name)
	}
	return argv[index+1], index + 1, nil
}

func duplicateOption(name string) error {
	return usageErrorf("option %s may be specified only once", name)
}

func cloneArgs(values []string) []string { return append([]string(nil), values...) }
