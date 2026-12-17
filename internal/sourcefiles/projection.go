package sourcefiles

import (
	"context"
	"fmt"
	"math"
	"time"
)

// A node remembers the first contributor even when it only created a parent.
type mappedNode struct {
	location, source string
	file             *SourceFile
	backing          BackingReference
	merged           bool
	children         map[string]*mappedNode
}

func (n *mappedNode) insert(ctx context.Context, r mapping, e SourceEntry, branches map[string]*selection) error {
	if r.target == "" {
		if e.file != nil {
			return fmt.Errorf("%s: file %q cannot map to the view root", r.location, r.source)
		}
		return n.expand(ctx, r, e, "")
	}
	path := ""
	for _, name := range splitRelative(r.target) {
		path = joinRelative(path, name)
		child, err := n.child(name, path, r.location, r.source)
		if err != nil {
			return err
		}
		n = child
		if path != r.target && r.source == r.target {
			n.contribute(branches[path].entry.directory.backing)
		}
	}
	return n.expand(ctx, r, e, path)
}

func (n *mappedNode) child(name, path, location, source string) (*mappedNode, error) {
	if n.children == nil {
		n.children = make(map[string]*mappedNode)
	}
	child := n.children[name]
	if child == nil {
		child = &mappedNode{location: location, source: source}
		n.children[name] = child
	} else if child.file != nil {
		return nil, child.conflict(location, source, path)
	}
	return child, nil
}

func (n *mappedNode) conflict(location, source, path string) error {
	return fmt.Errorf("conflict at target %s between %s and %s (sources %q and %q)", diagnosticText(fmt.Sprintf("%q", path)), location, n.location, source, n.source)
}

func (n *mappedNode) contribute(ref BackingReference) {
	if n.backing.relativePath == "" {
		n.backing = ref
	} else if n.backing != ref {
		n.merged = true
	}
}

func (n *mappedNode) expand(ctx context.Context, r mapping, e SourceEntry, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.file != nil {
		if n.backing.relativePath != "" || len(n.children) != 0 {
			return n.conflict(r.location, e.RelativePath(), path)
		}
		n.file = e.file
		return nil
	}
	if path != "" {
		n.contribute(e.directory.backing)
	}
	for _, c := range e.directory.children {
		target := joinRelative(path, c.Name())
		child, err := n.child(c.Name(), target, r.location, c.RelativePath())
		if err != nil {
			return err
		}
		if err := child.expand(ctx, r, c, target); err != nil {
			return err
		}
	}
	return nil
}

func (n *mappedNode) freeze(ctx context.Context, path string, started time.Time, total *uint64) (SourceDirectory, error) {
	children := make([]SourceEntry, 0, len(n.children))
	for name, c := range n.children {
		if err := ctx.Err(); err != nil {
			return SourceDirectory{}, err
		}
		target := joinRelative(path, name)
		if c.file != nil {
			f := *c.file
			if f.size > math.MaxUint64-*total {
				return SourceDirectory{}, fmt.Errorf("%s: logical byte total overflows at %q", c.location, target)
			}
			*total += f.size
			f.relativePath = target
			children = append(children, fileEntry(f))
		} else {
			dir, err := c.freeze(ctx, target, started, total)
			if err != nil {
				return SourceDirectory{}, err
			}
			children = append(children, directoryEntry(dir))
		}
	}
	d, err := newSourceDirectory(path, n.backing, children)
	if n.merged || n.backing.relativePath == "" {
		d.backing = BackingReference{}
		d.virtualTime = started
	}
	return d, err
}
