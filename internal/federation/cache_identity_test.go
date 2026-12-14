package federation

import (
	"context"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

func TestManagerCachesWorkloadClientsByImpersonationIdentity(t *testing.T) {
	const clusterName = "remote-cluster"
	const namespace = "org-acme"
	manager := setupTestManager(t,
		[]*unstructured.Unstructured{createTestCAPICluster(clusterName, namespace)},
		[]*corev1.Secret{createTestKubeconfigSecret(clusterName, namespace, CAPISecretKey, testValidKubeconfig)},
	)
	identity := &UserInfo{Email: testUserEmail, Groups: []string{"dev", "qa"}, Extra: map[string][]string{"sub": {"first"}}}
	clientset, err := manager.GetClient(t.Context(), clusterName, identity)
	require.NoError(t, err)
	dynamicClient, err := manager.GetDynamicClient(t.Context(), clusterName, identity)
	require.NoError(t, err)
	config, err := manager.GetRestConfig(t.Context(), clusterName, identity)
	require.NoError(t, err)
	require.Equal(t, identity.Email, config.Impersonate.UserName)
	require.ElementsMatch(t, identity.Groups, config.Impersonate.Groups)
	require.Equal(t, []string{"first"}, config.Impersonate.Extra["sub"])
	require.Equal(t, []string{ImpersonationAgentName}, config.Impersonate.Extra[ImpersonationAgentExtraKey])

	reordered := &UserInfo{Email: identity.Email, Groups: []string{"qa", "dev"}, Extra: identity.Extra}
	cachedConfig, err := manager.GetRestConfig(t.Context(), clusterName, reordered)
	require.NoError(t, err)
	require.Same(t, config, cachedConfig)
	require.Equal(t, []string{"qa", "dev"}, reordered.Groups)

	changedGroups := &UserInfo{Email: identity.Email, Groups: []string{"dev"}, Extra: identity.Extra}
	changedClientset, err := manager.GetClient(t.Context(), clusterName, changedGroups)
	require.NoError(t, err)
	require.NotSame(t, clientset, changedClientset)
	changedConfig, err := manager.GetRestConfig(t.Context(), clusterName, changedGroups)
	require.NoError(t, err)
	require.Equal(t, changedGroups.Groups, changedConfig.Impersonate.Groups)

	changedExtra := &UserInfo{Email: identity.Email, Groups: identity.Groups, Extra: map[string][]string{"sub": {"second"}}}
	changedDynamicClient, err := manager.GetDynamicClient(t.Context(), clusterName, changedExtra)
	require.NoError(t, err)
	require.NotSame(t, dynamicClient, changedDynamicClient)
	changedConfig, err = manager.GetRestConfig(t.Context(), clusterName, changedExtra)
	require.NoError(t, err)
	require.Equal(t, []string{"second"}, changedConfig.Impersonate.Extra["sub"])
}

type testBearerTokenContextKey struct{}

func testBearerToken(ctx context.Context) (string, bool) {
	token, ok := ctx.Value(testBearerTokenContextKey{}).(string)
	return token, ok
}

func TestManagerCachesManagementClientsByBearerCredential(t *testing.T) {
	authorization := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		authorization <- request.Header.Get("Authorization")
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"apiVersion":"v1","kind":"NamespaceList","items":[]}`)
	}))
	t.Cleanup(server.Close)
	provider := &OAuthClientProvider{clusterHost: server.URL}
	provider.SetTokenExtractor(testBearerToken)
	manager, err := NewManager(provider)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, manager.Close()) })

	user := &UserInfo{Email: testUserEmail}
	firstCtx := context.WithValue(t.Context(), testBearerTokenContextKey{}, "first")
	firstConfig, err := manager.GetRestConfig(firstCtx, "", user)
	require.NoError(t, err)
	require.Equal(t, "first", firstConfig.BearerToken)
	sameConfig, err := manager.GetRestConfig(firstCtx, "", user)
	require.NoError(t, err)
	require.Same(t, firstConfig, sameConfig)

	secondCtx := context.WithValue(t.Context(), testBearerTokenContextKey{}, "second")
	secondConfig, err := manager.GetRestConfig(secondCtx, "", user)
	require.NoError(t, err)
	require.Equal(t, "second", secondConfig.BearerToken)
	clientset, err := manager.GetClient(secondCtx, "", user)
	require.NoError(t, err)
	_, err = clientset.CoreV1().Namespaces().List(secondCtx, metav1.ListOptions{})
	require.NoError(t, err)
	require.Equal(t, "Bearer second", <-authorization)
}

func TestManagerCachesSSOWorkloadClientsByBearerCredential(t *testing.T) {
	const clusterName = "remote-cluster"
	const namespace = "org-acme"
	server := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	for _, testCase := range []struct {
		name           string
		disableCaching bool
	}{
		{name: "cache by credential"},
		{name: "skip cache", disableCaching: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			caConfigMap := createTestCAConfigMap(clusterName, namespace, DefaultCAConfigMapSuffix)
			caConfigMap.Data[CAConfigMapKey] = string(certificate)
			provider := &StaticClientProvider{
				Clientset: fake.NewClientset(caConfigMap),
				DynamicClient: createTestFakeDynamicClient(runtime.NewScheme(),
					createTestCAPIClusterWithEndpoint(clusterName, namespace, "api.example.com", 6443)),
			}
			config := DefaultSSOPassthroughConfig()
			config.TokenExtractor = testBearerToken
			config.DisableCaching = testCase.disableCaching
			manager, err := NewManager(provider,
				WithWorkloadClusterAuthMode(WorkloadClusterAuthModeSSOPassthrough),
				WithSSOPassthroughConfig(config),
			)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, manager.Close()) })

			user := &UserInfo{Email: testUserEmail}
			firstCtx := context.WithValue(t.Context(), testBearerTokenContextKey{}, "first")
			firstConfig, err := manager.GetRestConfig(firstCtx, clusterName, user)
			require.NoError(t, err)
			require.Equal(t, "first", firstConfig.BearerToken)
			nextConfig, err := manager.GetRestConfig(firstCtx, clusterName, user)
			require.NoError(t, err)
			if testCase.disableCaching {
				require.NotSame(t, firstConfig, nextConfig)
			} else {
				require.Same(t, firstConfig, nextConfig)
			}

			secondCtx := context.WithValue(t.Context(), testBearerTokenContextKey{}, "second")
			secondConfig, err := manager.GetRestConfig(secondCtx, clusterName, user)
			require.NoError(t, err)
			require.Equal(t, "second", secondConfig.BearerToken)
		})
	}
}
