/*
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

// Adapted from github.com/werf/nelm/v2@v2.4.0 pkg/action/chart_pack.go
// (newChartRegistryClient, newChartRepoRegistryClient, chartRepoPlainHTTP and
// hasChartRepoTLSOptions), modified: merged into one function,
// newRegistryClient, which takes no context (registry debug output off,
// output discarded) and no insecure-host list, and wraps the client
// construction error differently.
//
// Unlike the rest of this repository (Mozilla Public License 2.0), this file
// is licensed under the Apache License 2.0: see THIRD_PARTY_NOTICES.

package nelmclient

import (
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/werf/nelm/v2/pkg/common"
	"github.com/werf/nelm/v2/pkg/helm/intern/tlsutil"
	helmregistry "github.com/werf/nelm/v2/pkg/helm/pkg/registry"
)

// newRegistryClient builds a helm registry client exactly as nelm v2.4.0's
// actions do for a chart reference (pkg/action/chart_pack.go
// newChartRegistryClient and newChartRepoRegistryClient, which are not
// exported): the credentials file first and then the Docker store; the
// repository's basic auth sent only to the chart's own OCI host; plain HTTP
// for an insecure repository, and for a loopback host unless TLS options are
// set; the repository's TLS options; and ChartRepoRequestTimeout on every
// registry request, which bounds an OCI pull too. Re-check it against nelm
// on every nelm upgrade.
func newRegistryClient(chartRef string, repo common.ChartRepoConnectionOptions, credentialsPath string) (*helmregistry.Client, error) {
	var chartHosts []string
	if helmregistry.IsOCI(chartRef) {
		chartHosts = []string{strings.Split(strings.TrimPrefix(chartRef, helmregistry.OCIScheme+"://"), "/")[0]}
	}

	withTLSOptions := repo.ChartRepoCertPath != "" && repo.ChartRepoKeyPath != "" || repo.ChartRepoCAPath != "" || repo.ChartRepoSkipTLSVerify

	clientOpts := []helmregistry.ClientOption{
		helmregistry.ClientOptDebug(false),
		helmregistry.ClientOptEnableCache(true),
		helmregistry.ClientOptWriter(io.Discard),
		helmregistry.ClientOptCredentialsFile(credentialsPath),
		helmregistry.ClientOptBasicAuth(repo.ChartRepoBasicAuthUsername, repo.ChartRepoBasicAuthPassword),
		helmregistry.ClientOptBasicAuthHosts(chartHosts...),
		helmregistry.ClientOptPlainHTTPHost(func(host string) bool {
			return repo.ChartRepoInsecure || !withTLSOptions && helmregistry.IsLoopbackHost(host)
		}),
	}

	var transport http.RoundTripper

	if withTLSOptions {
		tlsConfig, err := tlsutil.NewTLSConfig(
			tlsutil.WithInsecureSkipVerify(repo.ChartRepoSkipTLSVerify),
			tlsutil.WithCertKeyPairFiles(repo.ChartRepoCertPath, repo.ChartRepoKeyPath),
			tlsutil.WithCAFile(repo.ChartRepoCAPath),
		)
		if err != nil {
			return nil, fmt.Errorf("build TLS config: %w", err)
		}

		transport = &http.Transport{
			TLSClientConfig: tlsConfig,
			Proxy:           http.ProxyFromEnvironment,
		}
	}

	if transport != nil || repo.ChartRepoRequestTimeout > 0 {
		if transport == nil {
			transport = helmregistry.NewTransport(false)
		}

		clientOpts = append(clientOpts, helmregistry.ClientOptHTTPClient(&http.Client{
			Transport: transport,
			Timeout:   repo.ChartRepoRequestTimeout,
		}))
	}

	client, err := helmregistry.NewClient(clientOpts...)
	if err != nil {
		return nil, fmt.Errorf("construct registry client: %w", err)
	}

	return client, nil
}
