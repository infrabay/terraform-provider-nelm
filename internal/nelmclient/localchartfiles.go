/*
Copyright The Helm Authors.
Copyright (c) 2023 Flant JSC

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Copied from github.com/werf/nelm/v2@v2.4.0
// pkg/helm/pkg/chart/loader/load_dependencies.go (getFilesFromLocalFilesystem,
// Nelm's copy of Helm's pkg/chart/loader/directory.go with a .werf-data
// exception), modified: renamed to localChartFiles and utf8BOM, doc comment
// added, blank lines added, the byte-order-mark trim moved into the append.
//
// Unlike the rest of this repository (Mozilla Public License 2.0), this file
// is licensed under the Apache License 2.0: see THIRD_PARTY_NOTICES.

package nelmclient

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/werf/nelm/v2/pkg/common"
	"github.com/werf/nelm/v2/pkg/helm/intern/sympath"
	"github.com/werf/nelm/v2/pkg/helm/pkg/chart/loader/archive"
	"github.com/werf/nelm/v2/pkg/helm/pkg/ignore"
	"github.com/werf/nelm/v2/pkg/werfdata"
)

// utf8BOM is the byte-order mark helm's loader strips from every chart file.
var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// localChartFiles returns the files of the chart directory dir exactly as
// nelm v2.4.0's chart loader reads them (pkg/helm/pkg/chart/loader
// getFilesFromLocalFilesystem, which nelm v2 no longer exports): every file
// the chart's .helmignore and helm's default rules leave in, except that
// .werf-data files (of the chart or of a dependency unpacked under charts/)
// are always read; symlinks followed; a file that is not regular, or larger
// than helm's archive limit, is an error; and each file's UTF-8 byte-order
// mark is dropped. Names are slash-separated and relative to dir. Re-check
// it against nelm on every nelm upgrade.
func localChartFiles(dir string) ([]*common.BufferedFile, error) {
	topdir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}

	rules := ignore.Empty()

	ifile := filepath.Join(topdir, ignore.HelmIgnore)
	if _, err := os.Stat(ifile); err == nil {
		r, err := ignore.ParseFile(ifile)
		if err != nil {
			return nil, err
		}

		rules = r
	}

	rules.AddDefaults()

	var files []*common.BufferedFile

	topdir += string(filepath.Separator)

	walk := func(name string, fi os.FileInfo, err error) error {
		n := strings.TrimPrefix(name, topdir)
		if n == "" {
			return nil
		}

		n = filepath.ToSlash(n)

		if err != nil {
			return err
		}

		if fi.IsDir() {
			if !werfdata.IsWerfDataFileInTree(n) && rules.Ignore(n, fi) {
				return filepath.SkipDir
			}

			return nil
		}

		if !werfdata.IsWerfDataFileInTree(n) && rules.Ignore(n, fi) {
			return nil
		}

		if !fi.Mode().IsRegular() {
			return fmt.Errorf("cannot load irregular file %s as it has file mode type bits set", name)
		}

		if fi.Size() > archive.MaxDecompressedFileSize {
			return fmt.Errorf("chart file %q is larger than the maximum file size %d", fi.Name(), archive.MaxDecompressedFileSize)
		}

		data, err := os.ReadFile(name)
		if err != nil {
			return fmt.Errorf("error reading %s: %w", n, err)
		}

		files = append(files, &common.BufferedFile{Name: n, Data: bytes.TrimPrefix(data, utf8BOM)})

		return nil
	}

	if err := sympath.Walk(topdir, walk); err != nil {
		return nil, err
	}

	return files, nil
}
