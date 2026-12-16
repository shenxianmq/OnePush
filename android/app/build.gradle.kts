import java.util.Properties

plugins {
    id("com.android.application") version "9.3.1"
}

val local = Properties()
rootProject.file("local.properties").takeIf { it.exists() }?.bufferedReader()?.use(local::load)

android {
    namespace = "top.onepush.android"
    compileSdk = 36

    defaultConfig {
        applicationId = "top.onepush.android"
        minSdk = 26
        targetSdk = 36
        versionCode = 1
        versionName = "1.0"
    }

    local.getProperty("one.signingDir")?.let { dir ->
        val releaseKey = signingConfigs.create("release") {
            storeFile = file("$dir/one.p12")
            storePassword = file("$dir/password").readText().trim()
            keyAlias = "one"
            keyPassword = storePassword
        }
        buildTypes.getByName("release").signingConfig = releaseKey
    }
}

dependencies {
    implementation("androidx.activity:activity-ktx:1.10.1")
    implementation("androidx.core:core-ktx:1.16.0")
    implementation("com.squareup.okhttp3:okhttp:4.12.0")
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-android:1.10.2")
}
